package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

var (
	querySafeRe      = regexp.MustCompile(`[^A-Za-z0-9 \-\*\?\.\'\"\(\)\x{4e00}-\x{9fff}]`)
	redundantTSWrapRe = regexp.MustCompile(`(?i)^\s*TS\s*=\s*\((.*)\)\s*$`)
	yearRangeRe      = regexp.MustCompile(`^\d{4}$|^\d{4}-\d{4}$`)
	docTypeRe        = regexp.MustCompile(`^[A-Za-z][A-Za-z \-]*$`)
	wosIDRe          = regexp.MustCompile(`^WOS:[A-Z0-9]+$`)
	cnkiClient       = NewCnkiClient()
)

func hasBalancedParens(s string) bool {
	depth := 0
	for _, ch := range s {
		if ch == '(' {
			depth++
		} else if ch == ')' {
			depth--
			if depth < 0 {
				return false
			}
		}
	}
	return depth == 0
}

func sanitizeQuery(query string) (string, error) {
	trimmed := strings.TrimSpace(query)
	if trimmed == "" {
		return "", fmt.Errorf("query cannot be empty")
	}
	// Strip redundant outer TS=(...) wrapper so callers passing a WoS field-tagged
	// query don't end up with TS=(TS ...).
	if m := redundantTSWrapRe.FindStringSubmatch(trimmed); len(m) > 1 && hasBalancedParens(m[1]) {
		trimmed = strings.TrimSpace(m[1])
	}
	cleaned := querySafeRe.ReplaceAllString(trimmed, " ")
	if !hasBalancedParens(cleaned) {
		cleaned = strings.ReplaceAll(cleaned, "(", " ")
		cleaned = strings.ReplaceAll(cleaned, ")", " ")
	}
	if strings.Count(cleaned, `"`)%2 != 0 {
		cleaned = strings.ReplaceAll(cleaned, `"`, " ")
	}
	re := regexp.MustCompile(`\s+`)
	cleaned = strings.TrimSpace(re.ReplaceAllString(cleaned, " "))
	if cleaned == "" {
		return "", fmt.Errorf("query is empty after sanitization")
	}
	return cleaned, nil
}

func backgroundMaintainer() {
	log.Println("[Background] Session maintainer started (challenge-aware).")
	checkOnce := func() {
		cfg := LoadConfig()
		user, pwd := GetCredentials(cfg)
		if strings.TrimSpace(user) == "" || pwd == "" {
			log.Println("[Background] 尚未配置账号密码，暂停自动登录保活。")
			return
		}
		if getPendingAuth() != nil {
			log.Println("[Background] 当前正在等待人工二次认证/验证码，暂停自动保活。")
			return
		}
		if reason := getAuthPaused(); reason != "" {
			log.Printf("[Background] 自动登录已暂停: %s\n", reason)
			return
		}

		if _, _, err := ensureWosSession(); err != nil {
			var chErr *AuthChallengeError
			if errors.As(err, &chErr) && chErr.Pending != nil {
				chErr.Pending.Service = "wos"
				chErr.Pending.ContinueAll = true
				setPendingAuth(chErr.Pending)
				emitDesktopEvent("auth:challenge", chErr.Pending.ToPublic())
				emitDesktopEvent("auth:updated", currentAuthStatus(false))
				log.Printf("[Background] WoS 认证需要人工步骤，已暂停自动重试: %v\n", err)
				return
			}
			setAuthPaused(err.Error())
			log.Printf("[Background] WoS 会话维护失败（已暂停自动重试，可在客户端手动登录）: %v\n", err)
			emitDesktopEvent("auth:updated", currentAuthStatus(false))
			return
		}
		log.Println("[Background] WOS Session ensured successfully.")

		if err := cnkiClient.ensureSession(); err != nil {
			var chErr *AuthChallengeError
			if errors.As(err, &chErr) && chErr.Pending != nil {
				chErr.Pending.Service = "cnki"
				setPendingAuth(chErr.Pending)
				emitDesktopEvent("auth:challenge", chErr.Pending.ToPublic())
				emitDesktopEvent("auth:updated", currentAuthStatus(false))
				log.Printf("[Background] CNKI 认证需要人工步骤，已暂停自动重试: %v\n", err)
				return
			}
			setAuthPaused(err.Error())
			log.Printf("[Background] CNKI 会话维护失败（已暂停自动重试，可在客户端手动登录）: %v\n", err)
			emitDesktopEvent("auth:updated", currentAuthStatus(false))
			return
		}
		log.Println("[Background] CNKI Session ensured successfully.")
		emitDesktopEvent("auth:updated", currentAuthStatus(false))
	}

	// Short initial delay so the desktop window appears instantly first.
	time.Sleep(2 * time.Second)
	checkOnce()
	ticker := time.NewTicker(2 * time.Hour)
	defer ticker.Stop()
	for range ticker.C {
		checkOnce()
	}
}

func setupServer() *server.MCPServer {
	s := server.NewMCPServer(
		mcpServerName,
		appVersion,
		server.WithToolCapabilities(true),
		server.WithInstructions(academicReadingInstructions),
	)

	s.AddTool(mcp.NewTool("search_literature",
		mcp.WithDescription("检索 Web of Science 文献，返回题录/摘要、总命中数与分页信息，不是全文。研究、综述或分析任务应筛选相关文献后主动调用 download_literature，再按 next_call 连续阅读全文。"),
		mcp.WithString("query", mcp.Required(), mcp.Description("The search query string")),
		mcp.WithNumber("limit", mcp.Description("每页返回数量（默认 10，最大 100）")),
		mcp.WithNumber("page", mcp.Description("页码，从 1 开始（默认 1）")),
	), searchLiteratureHandler)

	s.AddTool(mcp.NewTool("get_wos_paper_details",
		mcp.WithDescription("获取 WoS 题录和摘要元数据，不含论文全文。需要分析方法、结果或局限时继续调用 download_literature。"),
		mcp.WithString("wos_id", mcp.Required(), mcp.Description("The Web of Science ID (e.g., WOS:000295471900004)")),
	), getWosPaperDetailsHandler)

	s.AddTool(mcp.NewTool("search_cnki",
		mcp.WithDescription("检索知网文献，返回题录/摘要、总命中数与分页信息，不是全文。研究、综述或分析任务应筛选相关论文后主动调用 download_cnki_paper，再按 next_call 连续阅读全文。"),
		mcp.WithString("query", mcp.Required(), mcp.Description("Search query")),
		mcp.WithString("search_type", mcp.Description("搜索类型：主题/篇名/关键词/摘要/全文/作者/机构，默认主题")),
		mcp.WithNumber("limit", mcp.Description("每页返回数量（默认 10，知网单页支持 10/20/50；传入 >50 时按分页自动汇总上限 100）")),
		mcp.WithNumber("page", mcp.Description("页码，从 1 开始（默认 1）")),
	), searchCnkiHandler)

	s.AddTool(mcp.NewTool("download_literature",
		mcp.WithDescription("获取并开始阅读文献全文：按 DOI/WoS ID 查找开放 PDF，按知网 URL/标题下载知网 PDF，或下载直链 PDF。默认立即返回带页码的正文分段；有 next_call 时继续读取直到 has_more=false。至少提供一种文献标识。"),
		mcp.WithString("doi_or_wosid", mcp.Description("DOI、doi.org URL 或 WOS: 开头的 ID")),
		mcp.WithString("doi", mcp.Description("DOI（doi_or_wosid 的别名）")),
		mcp.WithString("url", mcp.Description("知网详情页 URL 或 HTTP(S) PDF 直链")),
		mcp.WithString("title", mcp.Description("知网文献标题；提供 DOI/URL 时仅作为保存文件名")),
		mcp.WithString("query", mcp.Description("知网检索词，未提供其他标识时使用")),
		mcp.WithString("subfolder", mcp.Description("download 下的子目录，支持多级目录")),
		mcp.WithBoolean("extract_text", mcp.DefaultBool(true), mcp.Description("下载后立即阅读正文，默认 true；仅保存文件时才设 false")),
		mcp.WithInteger("max_chars", mcp.DefaultNumber(defaultReadChars), mcp.Min(1), mcp.Max(maxReadChars), mcp.Description("本次正文字符数上限，默认 20000；超出后返回精确续读参数")),
	), downloadLiteratureHandler)

	s.AddTool(mcp.NewTool("export_wos_papers",
		mcp.WithDescription("Export WOS papers."),
		mcp.WithString("query", mcp.Required(), mcp.Description("Search query")),
		mcp.WithNumber("limit", mcp.Description("Limit")),
		mcp.WithString("year_range", mcp.Description("Year Range")),
		mcp.WithString("doc_type", mcp.Description("Document Type")),
		mcp.WithString("format", mcp.Description("Format (default bibtex)")),
	), exportWosPapersHandler)

	s.AddTool(mcp.NewTool("get_cnki_paper_detail",
		mcp.WithDescription("获取知网论文题录和摘要，不含全文。url/title 至少一个；研读任务应继续调用 download_cnki_paper 获取正文。"),
		mcp.WithString("url", mcp.Description("CNKI paper URL")),
		mcp.WithString("title", mcp.Description("（可选）文章标题，提供时直接通过搜索获取详情，更可靠")),
	), getCnkiPaperDetailHandler)

	s.AddTool(mcp.NewTool("find_best_match",
		mcp.WithDescription("在知网搜索并返回候选题录/摘要，不是全文。选定文章后调用 download_cnki_paper 下载并阅读。"),
		mcp.WithString("query", mcp.Required(), mcp.Description("Search query")),
		mcp.WithString("search_type", mcp.Description("搜索类型（主题/篇名/作者/关键词）")),
		mcp.WithNumber("limit", mcp.Description("结果数量 (default 5)")),
	), searchCnkiHandler)

	s.AddTool(mcp.NewTool("download_cnki_paper",
		mcp.WithDescription("下载知网 PDF 并立即开始阅读全文，默认返回带页码的正文分段和阅读进度。研究或综述时优先用于选定的论文；按 next_call 继续读取，不能把第一段当作全文。"),
		mcp.WithString("url", mcp.Description("知网文献详情页 URL (如 https://kns.cnki.net/kcms2/article/abstract?v=...)")),
		mcp.WithString("title", mcp.Description("文章标题（若未提供 URL，将自动按标题精确搜索并下载）")),
		mcp.WithString("query", mcp.Description("检索关键词（若未提供 URL/标题，将自动搜索第 1 篇匹配文献并下载）")),
		mcp.WithString("subfolder", mcp.Description("存放子文件夹名称（可选，如不填则存入当天日期目录或默认目录）")),
		mcp.WithBoolean("extract_text", mcp.DefaultBool(true), mcp.Description("默认 true：下载后立即返回正文；仅存档时设 false")),
		mcp.WithInteger("max_chars", mcp.DefaultNumber(defaultReadChars), mcp.Min(1), mcp.Max(maxReadChars), mcp.Description("每次正文字符数上限，默认 20000；超出部分通过 next_call 续读")),
	), downloadCnkiPaperHandler)

	s.AddTool(mcp.NewTool("list_downloaded_papers",
		mcp.WithDescription("查看 download 沙盒目录下的已下载文献与文件列表"),
		mcp.WithString("subfolder", mcp.Description("子文件夹路径（可选，留空查看整个 download 目录）")),
	), listDownloadedPapersHandler)

	s.AddTool(paperReadingTool("read_paper_content", "读取指定位置的 PDF 全文，支持本机绝对路径、file:// URI、download 相对路径；也可读取沙盒内 TXT/JSON/Markdown。返回页码、覆盖范围及 next_call；持续续读直到 has_more=false，并报告未提取的页面。"), readPaperContentHandler)
	s.AddTool(paperReadingTool("read_pdf", "直接读取用户指定本地路径的 PDF，无需先下载或移入 download。支持 Windows/Linux/macOS 绝对路径和 file:// URI，可按页选择或按字符连续阅读全文。路径属于 MCP 服务器所在机器。"), readPDFHandler)

	s.AddTool(mcp.NewTool("format_citation",
		mcp.WithDescription("Format citation string"),
		mcp.WithString("title", mcp.Required(), mcp.Description("Title")),
		mcp.WithString("authors", mcp.Required(), mcp.Description("Authors")),
		mcp.WithString("source", mcp.Required(), mcp.Description("Source")),
		mcp.WithString("year", mcp.Required(), mcp.Description("Year")),
	), formatCitationHandler)

	s.AddTool(mcp.NewTool("export_cnki_papers",
		mcp.WithDescription("Export CNKI papers"),
		mcp.WithString("papers_json", mcp.Required(), mcp.Description("Papers JSON string")),
		mcp.WithString("format", mcp.Description("Format")),
	), exportCnkiPapersHandler)

	s.AddResource(mcp.NewResource("cnki://status",
		"CNKI Server Status",
		mcp.WithMIMEType("application/json"),
	), getStatusResourceHandler)

	s.AddResource(mcp.NewResource("cnki://search-types",
		"CNKI Search Types",
		mcp.WithMIMEType("application/json"),
	), getSearchTypesResourceHandler)

	return s
}

func main() {
	forceStdio := false
	forceHeadless := false
	noHTTP := false
	overridePort := 0
	for i := 1; i < len(os.Args); i++ {
		arg := os.Args[i]
		if strings.HasPrefix(arg, "--port=") {
			val := strings.TrimPrefix(arg, "--port=")
			p, err := strconv.Atoi(val)
			if err != nil || p < 1 || p > 65535 {
				fmt.Fprintf(os.Stderr, "invalid --port value %q (must be 1-65535)\n", val)
				os.Exit(2)
			}
			overridePort = p
			continue
		}
		switch arg {
		case "--stdio":
			forceStdio = true
		case "--headless":
			forceHeadless = true
		case "--no-http":
			noHTTP = true
		case "--port":
			if i+1 >= len(os.Args) {
				fmt.Fprintln(os.Stderr, "--port requires a port number (1-65535)")
				os.Exit(2)
			}
			p, err := strconv.Atoi(os.Args[i+1])
			if err != nil || p < 1 || p > 65535 {
				fmt.Fprintf(os.Stderr, "invalid --port value %q (must be 1-65535)\n", os.Args[i+1])
				os.Exit(2)
			}
			overridePort = p
			i++
		case "--version", "-v":
			fmt.Printf("%s v%s\n", appName, appVersion)
			return
		case "--help", "-h":
			fmt.Printf("%s v%s\n\nUsage:\n  %s [flags]\n\nFlags:\n  --stdio      Run MCP over stdin/stdout\n  --no-http    Disable HTTP listener in --stdio mode (lightweight)\n  --headless   Run multi-protocol HTTP server without GUI (/mcp, /sse, /jsonrpc, /api/*)\n  --port N     Override HTTP listening port\n  --version    Show version\n", appName, appVersion, filepath.Base(os.Args[0]))
			return
		}
	}

	isPiped := isStdinPiped()

	// Log file for ongoing diagnostics. Writes to logRingWriter -> logFile (and
	// os.Stderr in headless/stdio mode), keeping os.Stdout strictly clean for MCP JSON-RPC.
	logFile := openLogFile()
	if forceStdio || forceHeadless || isPiped {
		if logFile != nil {
			log.SetOutput(&logRingWriter{underlying: io.MultiWriter(logFile, os.Stderr)})
		} else {
			log.SetOutput(&logRingWriter{underlying: os.Stderr})
		}
		log.Printf("--- Session start: %s v%s (pid=%d) ---\n", appName, appVersion, os.Getpid())

		go backgroundMaintainer()

		if !noHTTP {
			addr, host, _, listenPublic := configuredListenAddr()
			hasOverride := false
			if overridePort > 0 {
				addr = fmt.Sprintf("%s:%d", host, overridePort)
				hasOverride = true
			}
			if err := mcpHTTPManager.StartWithAddr(addr, listenPublic, hasOverride); err != nil {
				if forceStdio || isPiped {
					log.Printf("[Main] HTTP listener unavailable on %s (%v); continuing in stdio-only mode.\n", addr, err)
				} else {
					log.Fatalf("[Main] Failed to start HTTP server on %s: %v\n", addr, err)
				}
			}
		} else {
			log.Println("[Main] Running in lightweight stdio-only mode (--no-http).")
		}

		if forceStdio || (!forceHeadless && isPiped) {
			log.Println("[Stdio] Starting MCP server on stdio...")
			if err := server.ServeStdio(sharedMCPServer()); err != nil {
				log.Printf("[Stdio] Stdio session ended: %v\n", err)
			}
			_ = mcpHTTPManager.Stop()
			return
		}

		sigChan := make(chan os.Signal, 1)
		signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)
		<-sigChan
		log.Println("[Main] Server shutting down.")
		_ = mcpHTTPManager.Stop()
		return
	}

	if logFile != nil {
		log.SetOutput(&logRingWriter{underlying: logFile})
	} else {
		log.SetOutput(&logRingWriter{underlying: io.Discard})
	}
	log.Printf("--- Session start: %s v%s (pid=%d) ---\n", appName, appVersion, os.Getpid())
	runDesktopGUI()
}

const maxDebugLogBytes int64 = 2 << 20 // 2 MiB

var activeLogFilePath string

func currentLogFilePath() string {
	if activeLogFilePath != "" {
		return activeLogFilePath
	}
	return filepath.Join(filepath.Dir(ConfigPath), "debug.log")
}

// openLogFile opens the debug log file in append mode (rotating to debug.log.old
// when exceeding maxDebugLogBytes) so prior sessions remain available for diagnosis.
// Log output is written to logFile and os.Stderr, keeping os.Stdout clean for MCP JSON-RPC.
func openLogFile() *os.File {
	var candidates []string
	if exe, err := os.Executable(); err == nil {
		candidates = append(candidates, filepath.Join(filepath.Dir(exe), "debug.log"))
	}
	if cwd, err := os.Getwd(); err == nil {
		candidates = append(candidates, filepath.Join(cwd, "debug.log"))
	}
	candidates = append(candidates, filepath.Join(os.TempDir(), "wos_mcp_go_debug.log"))
	f := openLogFileAt(candidates, maxDebugLogBytes)
	if f != nil {
		activeLogFilePath = f.Name()
	}
	return f
}

func openLogFileAt(candidates []string, maxBytes int64) *os.File {
	for _, p := range candidates {
		if dir := filepath.Dir(p); dir != "" {
			_ = os.MkdirAll(dir, 0755)
		}
		if fi, err := os.Lstat(p); err == nil {
			if fi.Mode()&os.ModeSymlink != 0 {
				continue // Never follow symlinks when opening log files (prevents /tmp symlink attacks).
			}
			if maxBytes > 0 && fi.Size() >= maxBytes {
				oldPath := p + ".old"
				if oldInfo, oldErr := os.Lstat(oldPath); oldErr != nil || oldInfo.Mode()&os.ModeSymlink == 0 {
					_ = os.Remove(oldPath)
					_ = os.Rename(p, oldPath)
				}
			}
		}
		f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
		if err == nil {
			return f
		}
	}
	return nil
}

func searchLiteratureHandler(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args, ok := request.Params.Arguments.(map[string]interface{})
	if !ok {
		return mcp.NewToolResultError("invalid arguments"), nil
	}
	query, ok := args["query"].(string)
	if !ok {
		return mcp.NewToolResultError("query is required"), nil
	}

	limit, err := integerArg(args, "limit", 10, 1, 100)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	page, err := integerArg(args, "page", 1, 1, 1000)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}

	log.Printf("[MCP] search_literature called: query=%q, page=%d, limit=%d\n", query, page, limit)
	startedAt := time.Now()

	res, err := searchWosPage(ctx, query, page, limit)
	if err != nil {
		log.Printf("[MCP Error] search_literature failed: %v\n", err)
		RecordActivity("search", "wos", "MCP WoS 检索失败", query, time.Since(startedAt).Milliseconds(), "error")
		return mcp.NewToolResultError(err.Error()), nil
	}

	if len(res.Results) == 0 {
		return mcp.NewToolResultText(fmt.Sprintf("Found 0 records on page %d. Total reported: %d", page, res.Total)), nil
	}

	out := fmt.Sprintf("Found **%d** total results in WoS (page **%d**, showing **%d**, has_more=%v).\n\n| # | Title | Authors | Source | Year | DOI | WoS ID |\n|---|-------|---------|--------|------|-----|--------|\n", res.Total, res.Page, len(res.Results), res.HasMore)
	next := make([]ToolCall, 0, len(res.Results)+1)
	offset := (res.Page - 1) * res.PageSize
	for idx, rec := range res.Results {
		out += fmt.Sprintf("| %d | %s | %s | %s | %s | %s | %s |\n", offset+idx+1, rec.Title, rec.Authors, rec.Source, rec.Year, rec.DOI, rec.WoSID)
		identifier := rec.DOI
		if identifier == "" {
			identifier = rec.WoSID
		}
		if identifier != "" {
			next = append(next, ToolCall{"download_literature", map[string]any{"doi_or_wosid": identifier}})
		}
	}
	if res.HasMore {
		next = append(next, ToolCall{"search_literature", map[string]any{"query": query, "page": res.Page + 1, "limit": res.PageSize}})
	}

	RecordActivity("search", "wos", "MCP WoS 检索: "+query, fmt.Sprintf("第 %d 页返回 %d 条（共 %d 条）", res.Page, len(res.Results), res.Total), time.Since(startedAt).Milliseconds(), "ok")
	return metadataResult(out, next...), nil
}

func getWosPaperDetailsHandler(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args, ok := request.Params.Arguments.(map[string]interface{})
	if !ok {
		return mcp.NewToolResultError("invalid arguments"), nil
	}
	wosId, ok := args["wos_id"].(string)
	if !ok {
		return mcp.NewToolResultError("wos_id is required"), nil
	}
	if !wosIDRe.MatchString(wosId) {
		return mcp.NewToolResultError("invalid wos_id format"), nil
	}

	log.Printf("[MCP] get_wos_paper_details called: wos_id=%s\n", wosId)

	var body []byte
	for attempt := 0; attempt < 2; attempt++ {
		sid, cookies, err := ensureWosSession()
		if err != nil {
			log.Printf("[MCP Error] get_wos_paper_details ensureWosSession failed: %v\n", err)
			return mcp.NewToolResultError(fmt.Sprintf("Session error: %v", err)), nil
		}

		reqURL := fmt.Sprintf("https://www.webofscience.com/api/wosnx/core/runQuerySearch?SID=%s", sid)
		payload := map[string]interface{}{
			"product":     "WOSCC",
			"searchMode":  "general",
			"viewType":    "search",
			"serviceMode": "summary",
			"search": map[string]interface{}{
				"mode":     "general",
				"database": "WOSCC",
				"query":    []map[string]interface{}{{"rowField": "UT", "rowText": wosId}},
			},
			"retrieve": map[string]interface{}{
				"first":   1,
				"count":   1,
				"history": false,
				"jcr":     true,
				"sort":    "relevance",
				"locale":  "en",
			},
		}

		data, _ := json.Marshal(payload)
		req, err := http.NewRequestWithContext(ctx, "POST", reqURL, bytes.NewBuffer(data))
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		req.Header.Set("User-Agent", userAgent)
		req.Header.Set("Origin", "https://www.webofscience.com")
		req.Header.Set("Referer", "https://www.webofscience.com/wos/woscc/summary")
		req.Header.Set("Content-Type", "text/plain;charset=UTF-8")
		req.Header.Set("Accept", "application/x-ndjson, application/json, text/plain, */*")
		addWosCookies(req, cookies)

		client := &http.Client{Timeout: 15 * time.Second, Transport: newUTLSTransport()}
		resp, err := client.Do(req)
		if err != nil {
			client.CloseIdleConnections()
			return mcp.NewToolResultError(err.Error()), nil
		}
		body, err = io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		resp.Body.Close()
		client.CloseIdleConnections()
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		expired := resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden ||
			strings.Contains(string(body), "Server.sessionExpired")
		if expired {
			invalidateWosSID()
			if attempt == 0 {
				continue
			}
			return mcp.NewToolResultError(fmt.Sprintf("WoS details request failed (HTTP %d, session expired)", resp.StatusCode)), nil
		}
		if resp.StatusCode != http.StatusOK {
			return mcp.NewToolResultError(fmt.Sprintf("WoS details request failed (HTTP %d)", resp.StatusCode)), nil
		}
		break
	}
	parsedData, _ := parseWosResponse(body)

	var recordsData map[string]interface{}
	for _, item := range parsedData {
		if key, ok := item["key"].(string); ok && key == "records" {
			if pl, ok := item["payload"].(map[string]interface{}); ok {
				recordsData = pl
			}
		}
	}

	if len(recordsData) == 0 {
		return mcp.NewToolResultError("Record not found"), nil
	}

	resJson, _ := json.MarshalIndent(recordsData, "", "  ")
	return metadataResult(string(resJson), ToolCall{"download_literature", map[string]any{"doi_or_wosid": wosId}}), nil
}

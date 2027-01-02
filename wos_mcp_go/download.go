package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
)

func safeDownloadDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	cleanHost := strings.Trim(strings.ToLower(host), "[]")
	if cleanHost == "localhost" || strings.HasSuffix(cleanHost, ".localhost") || cleanHost == "metadata.google.internal" {
		return nil, fmt.Errorf("blocked download target host: %s", cleanHost)
	}
	dialer := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
	if ip := net.ParseIP(cleanHost); ip != nil {
		if isBlockedDownloadIP(ip) {
			return nil, fmt.Errorf("blocked private or loopback IP: %s", ip)
		}
		return dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
	}
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, cleanHost)
	if err != nil {
		return nil, err
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("host %s resolved to no addresses", cleanHost)
	}
	var allowed []net.IP
	for _, a := range addrs {
		if isBlockedDownloadIP(a.IP) {
			return nil, fmt.Errorf("host %s resolved to blocked IP %s", cleanHost, a.IP)
		}
		allowed = append(allowed, a.IP)
	}
	var lastErr error
	for _, ip := range allowed {
		conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

func escapeDOIPath(doi string) string {
	parts := strings.Split(doi, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}

var (
	validateDownloadURL  = validateExternalDownloadURL
	literatureHTTPClient = &http.Client{
		Timeout: 90 * time.Second,
		Transport: &http.Transport{
			DialContext:           safeDownloadDialContext,
			MaxIdleConns:          16,
			IdleConnTimeout:       60 * time.Second,
			TLSHandshakeTimeout:   15 * time.Second,
			ResponseHeaderTimeout: 30 * time.Second,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return fmt.Errorf("stopped after 10 redirects")
			}
			return validateDownloadURL(req.Context(), req.URL.String())
		},
	}
)

func isBlockedDownloadIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() ||
		ip.IsInterfaceLocalMulticast() {
		return true
	}
	if ip4 := ip.To4(); ip4 != nil {
		if ip4[0] == 0 || ip4[0] >= 240 {
			return true // 0.0.0.0/8 ("this network") and 240.0.0.0/4 (reserved/broadcast)
		}
		if ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127 {
			return true // Carrier-grade NAT 100.64.0.0/10
		}
	}
	// Block NAT64 well-known prefix 64:ff9b::/96 (can embed private/loopback IPv4).
	if len(ip) == net.IPv6len && ip.To4() == nil &&
		ip[0] == 0x00 && ip[1] == 0x64 && ip[2] == 0xff && ip[3] == 0x9b &&
		ip[4] == 0 && ip[5] == 0 && ip[6] == 0 && ip[7] == 0 &&
		ip[8] == 0 && ip[9] == 0 && ip[10] == 0 && ip[11] == 0 {
		return true
	}
	return false
}

func validateExternalDownloadURL(ctx context.Context, rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil {
		return fmt.Errorf("expected an HTTP(S) PDF URL")
	}
	host := strings.Trim(strings.ToLower(u.Hostname()), "[]")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || host == "metadata.google.internal" {
		return fmt.Errorf("blocked download target host: %s", host)
	}
	if ip := net.ParseIP(host); ip != nil {
		if isBlockedDownloadIP(ip) {
			return fmt.Errorf("blocked private or loopback IP: %s", ip)
		}
		return nil
	}
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return fmt.Errorf("resolve download host %s: %w", host, err)
	}
	if len(addrs) == 0 {
		return fmt.Errorf("download host %s resolved to no addresses", host)
	}
	for _, a := range addrs {
		if isBlockedDownloadIP(a.IP) {
			return fmt.Errorf("download host %s resolves to blocked IP %s", host, a.IP)
		}
	}
	return nil
}

func extractToolResultText(res *mcp.CallToolResult) string {
	if res == nil {
		return ""
	}
	var parts []string
	for _, c := range res.Content {
		if tc, ok := c.(mcp.TextContent); ok && strings.TrimSpace(tc.Text) != "" {
			parts = append(parts, strings.TrimSpace(tc.Text))
		}
	}
	if len(parts) > 0 {
		return strings.Join(parts, "\n")
	}
	return fmt.Sprintf("%v", res.Content)
}

func isCNKIURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "cnki.net" || strings.HasSuffix(host, ".cnki.net") || host == "cnki.com.cn" || strings.HasSuffix(host, ".cnki.com.cn")
}

func normalizeDOI(raw string) string {
	value := strings.TrimSpace(raw)
	if strings.HasPrefix(strings.ToLower(value), "doi:") {
		value = strings.TrimSpace(value[4:])
	}
	if u, err := url.Parse(value); err == nil && (strings.EqualFold(u.Hostname(), "doi.org") || strings.EqualFold(u.Hostname(), "dx.doi.org")) {
		value = strings.TrimPrefix(u.Path, "/")
	}
	return value
}

func isValidDOI(doi string) bool {
	if !strings.HasPrefix(doi, "10.") || !strings.Contains(doi, "/") {
		return false
	}
	for _, r := range doi {
		if r <= 0x20 || r == 0x7f {
			return false
		}
	}
	for _, seg := range strings.Split(doi, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

func downloadLiteratureHandler(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args, ok := request.Params.Arguments.(map[string]any)
	if !ok {
		return mcp.NewToolResultError("invalid arguments"), nil
	}
	extract, maxChars, err := downloadReadOptions(args)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	subfolder, _ := args["subfolder"].(string)
	if _, err := sanitizeSandboxPath(subfolder); err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	identifier := ""
	explicitDOI := false
	for _, key := range []string{"doi_or_wosid", "doi", "url", "title", "query"} {
		if value, ok := args[key].(string); ok && strings.TrimSpace(value) != "" {
			identifier = strings.TrimSpace(value)
			if key == "doi" {
				explicitDOI = true
			}
			break
		}
	}
	if identifier == "" {
		return mcp.NewToolResultError("请提供 DOI、WoS ID、知网标题/关键词或 PDF URL"), nil
	}
	normalized := normalizeDOI(identifier)
	isDOI := isValidDOI(normalized)
	if explicitDOI && !isDOI {
		return mcp.NewToolResultError(fmt.Sprintf("无效的 DOI 格式: %q", identifier)), nil
	}
	u, _ := url.Parse(identifier)
	isURL := u != nil && (u.Scheme == "http" || u.Scheme == "https")
	upperID := strings.ToUpper(identifier)
	isWosIDPrefix := strings.HasPrefix(upperID, "WOS:")
	if isCNKIURL(identifier) || (!isDOI && !isURL && !isWosIDPrefix && !strings.Contains(identifier, "://")) {
		cnkiArgs := make(map[string]any, len(args))
		for key, value := range args {
			cnkiArgs[key] = value
		}
		if isCNKIURL(identifier) {
			cnkiArgs["url"] = identifier
		} else if _, exists := cnkiArgs["title"]; !exists {
			cnkiArgs["title"] = identifier
		}
		request.Params.Arguments = cnkiArgs
		return downloadCnkiPaperHandler(ctx, request)
	}
	if isURL && !isDOI {
		name, _ := args["title"].(string)
		paper, err := downloadPDFURL(ctx, literatureHTTPClient, identifier, subfolder, name)
		if err != nil {
			return mcp.NewToolResultError(fmt.Sprintf("PDF 下载失败: %v", err)), nil
		}
		paper.Title = name
		return downloadedPaperResult(ctx, paper, extract, maxChars), nil
	}
	doi := normalized
	if !isDOI {
		if !wosIDRe.MatchString(upperID) {
			return mcp.NewToolResultError("无法识别文献标识；使用 DOI、WOS: ID、知网标题或 HTTP(S) PDF URL"), nil
		}
		doi, err = resolveWOSDOI(ctx, upperID)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		if !isValidDOI(doi) {
			return mcp.NewToolResultError(fmt.Sprintf("WoS 返回的 DOI 格式无效: %q", doi)), nil
		}
	}
	email := strings.TrimSpace(os.Getenv("UNPAYWALL_EMAIL"))
	if email == "" {
		email = strings.TrimSpace(getStr(LoadConfig(), "unpaywall_email"))
	}
	address, err := mail.ParseAddress(email)
	if err != nil || address.Address != email {
		return mcp.NewToolResultError("DOI 下载需要 Unpaywall 联系邮箱。请在 config.json 配置 unpaywall_email，或设置 UNPAYWALL_EMAIL；也可直接提供 PDF url。"), nil
	}
	apiURL := "https://api.unpaywall.org/v2/" + escapeDOIPath(doi) + "?email=" + url.QueryEscape(email)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := literatureHTTPClient.Do(req)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("Unpaywall 查询失败: %v", err)), nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return mcp.NewToolResultError(fmt.Sprintf("Unpaywall 返回 HTTP %d，未获取全文 (DOI %s)", resp.StatusCode, doi)), nil
	}
	type location struct {
		PDF string `json:"url_for_pdf"`
	}
	var data struct {
		Title     string     `json:"title"`
		Best      location   `json:"best_oa_location"`
		Locations []location `json:"oa_locations"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&data); err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("Unpaywall 响应无效: %v", err)), nil
	}
	locations := append([]location{data.Best}, data.Locations...)
	seen := map[string]bool{}
	var failures []string
	customTitle, _ := args["title"].(string)
	customTitle = strings.TrimSpace(customTitle)
	for _, loc := range locations {
		if loc.PDF == "" || seen[loc.PDF] {
			continue
		}
		seen[loc.PDF] = true
		name := customTitle
		if name == "" {
			name = data.Title
		}
		if name == "" {
			name = doi
		}
		paper, err := downloadPDFURL(ctx, literatureHTTPClient, loc.PDF, subfolder, name)
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", loc.PDF, err))
			if ctx.Err() != nil {
				break
			}
			continue
		}
		paper.DOI = doi
		if data.Title != "" {
			paper.Title = data.Title
		} else {
			paper.Title = customTitle
		}
		return downloadedPaperResult(ctx, paper, extract, maxChars), nil
	}
	if len(failures) > 0 {
		return mcp.NewToolResultError("找到开放获取链接，但 PDF 下载失败，尚未阅读全文：\n" + strings.Join(failures, "\n")), nil
	}
	return mcp.NewToolResultError(fmt.Sprintf("DOI %s 暂无可下载的开放 PDF。可提供已有本地 PDF 路径调用 read_pdf；当前未获取全文。", doi)), nil
}

func resolveWOSDOI(ctx context.Context, id string) (string, error) {
	request := mcp.CallToolRequest{}
	request.Params.Arguments = map[string]any{"wos_id": id}
	result, err := getWosPaperDetailsHandler(ctx, request)
	if err != nil {
		return "", err
	}
	if result.IsError {
		return "", fmt.Errorf("WoS DOI 查询失败: %s", extractToolResultText(result))
	}
	metadata, ok := result.StructuredContent.(map[string]any)
	if !ok {
		return "", fmt.Errorf("WoS metadata response is unavailable")
	}
	raw, _ := metadata["content"].(string)
	var records map[string]map[string]any
	if err := json.Unmarshal([]byte(raw), &records); err != nil {
		return "", fmt.Errorf("invalid WoS records: %w", err)
	}
	for _, record := range records {
		if doi, ok := record["doi"].(string); ok && doi != "" {
			return normalizeDOI(doi), nil
		}
	}
	return "", fmt.Errorf("WoS 文献 %s 未返回 DOI；可提供 PDF URL 或本地 PDF", id)
}

func downloadPDFURL(ctx context.Context, client *http.Client, rawURL, subfolder, name string) (DownloadedPaper, error) {
	if err := ctx.Err(); err != nil {
		return DownloadedPaper{}, err
	}
	if err := validateDownloadURL(ctx, rawURL); err != nil {
		return DownloadedPaper{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return DownloadedPaper{}, err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/pdf,application/octet-stream;q=0.9,*/*;q=0.5")
	resp, err := client.Do(req)
	if err != nil {
		return DownloadedPaper{}, err
	}
	defer resp.Body.Close()
	paper, err := savePDFResponse(resp, subfolder, name)
	paper.SourceURL = rawURL
	return paper, err
}

// Only publish a completed, PDF-shaped response. Temporary names also keep
// repeated downloads from overwriting an existing paper with the same title.
func savePDFResponse(resp *http.Response, subfolder, name string) (DownloadedPaper, error) {
	if resp.StatusCode != http.StatusOK {
		return DownloadedPaper{}, fmt.Errorf("download returned HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > maxPaperBytes {
		return DownloadedPaper{}, fmt.Errorf("PDF exceeds %s", FormatFileSize(maxPaperBytes))
	}
	reader := bufio.NewReader(resp.Body)
	header, err := reader.Peek(512)
	if err != nil && err != io.EOF {
		return DownloadedPaper{}, err
	}
	trimmedHeader := bytes.TrimSpace(bytes.TrimPrefix(header, []byte{0xef, 0xbb, 0xbf}))
	if !bytes.HasPrefix(trimmedHeader, []byte("%PDF-")) {
		return DownloadedPaper{}, fmt.Errorf("response is not PDF data (possibly an HTML login page, CAJ, or an access denial)")
	}
	if name == "" {
		name = ParseContentDispositionFilename(resp.Header.Get("Content-Disposition"))
	}
	name = sanitizeFilename(name)
	if ext := filepath.Ext(name); strings.EqualFold(ext, ".pdf") || strings.EqualFold(ext, ".caj") {
		name = strings.Trim(strings.TrimSuffix(name, ext), ". ")
	}
	if name == "" {
		name = "paper"
	}
	stem := []rune(name)
	if len(stem) > 80 {
		stem = []rune(strings.Trim(string(stem[:80]), ". "))
	}
	if len(stem) == 0 {
		stem = []rune("paper")
	}
	relFolder, absFolder, err := EnsureSandboxFolder(subfolder)
	if err != nil {
		return DownloadedPaper{}, err
	}
	f, err := os.CreateTemp(absFolder, string(stem)+"-*.pdf.part")
	if err != nil {
		return DownloadedPaper{}, err
	}
	tempPath := f.Name()
	defer func() { f.Close(); os.Remove(tempPath) }()
	written, err := io.Copy(f, io.LimitReader(reader, maxPaperBytes+1))
	if err != nil {
		return DownloadedPaper{}, fmt.Errorf("incomplete download: %w", err)
	}
	if written > maxPaperBytes {
		return DownloadedPaper{}, fmt.Errorf("PDF exceeds %s", FormatFileSize(maxPaperBytes))
	}
	if resp.ContentLength >= 0 && written != resp.ContentLength {
		return DownloadedPaper{}, fmt.Errorf("incomplete download: received %d of %d bytes", written, resp.ContentLength)
	}
	logicalSize, err := pdfLogicalEnd(f, written)
	if err != nil {
		return DownloadedPaper{}, fmt.Errorf("incomplete PDF: %w", err)
	}
	if logicalSize != written {
		if err := f.Truncate(logicalSize); err != nil {
			return DownloadedPaper{}, fmt.Errorf("trim PDF trailing data: %w", err)
		}
		written = logicalSize
	}
	if err := f.Close(); err != nil {
		return DownloadedPaper{}, err
	}
	finalPath := strings.TrimSuffix(tempPath, ".part")
	if err := os.Rename(tempPath, finalPath); err != nil {
		return DownloadedPaper{}, err
	}
	return DownloadedPaper{FilePath: finalPath, RelativePath: filepath.ToSlash(filepath.Join(relFolder, filepath.Base(finalPath))), Filename: filepath.Base(finalPath), SizeBytes: written}, nil
}

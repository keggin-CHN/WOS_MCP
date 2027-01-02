package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mark3labs/mcp-go/server"
)

const (
	appName       = "njfu wos"
	mcpServerName = "njfu-wos"
	appVersion    = "1.3.4"
	maxRPCBodyLen = 4 << 20 // 4 MiB
)

var (
	serverStartedAt = time.Now()
	sharedMCPServer = sync.OnceValue(setupServer)
)

// ProtocolEndpoint describes one supported transport/protocol endpoint.
type ProtocolEndpoint struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Protocol    string `json:"protocol"`
	Method      string `json:"method"`
	URL         string `json:"url"`
	Description string `json:"description"`
	Recommended bool   `json:"recommended,omitempty"`
}

// ToolParamDoc describes one parameter of an MCP tool.
type ToolParamDoc struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	Required    bool   `json:"required"`
	Description string `json:"description"`
	Default     string `json:"default,omitempty"`
}

// ToolDoc describes an MCP tool exposed by the server.
type ToolDoc struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Params      []ToolParamDoc `json:"params"`
}

// ResourceDoc describes an MCP resource exposed by the server.
type ResourceDoc struct {
	URI         string `json:"uri"`
	Name        string `json:"name"`
	MIMEType    string `json:"mime_type"`
	Description string `json:"description,omitempty"`
}

// APIDocsPayload is the single source of truth for /api/info, /api/docs, and the desktop UI.
type APIDocsPayload struct {
	AppName     string             `json:"app_name"`
	ServerName  string             `json:"server_name"`
	Version     string             `json:"version"`
	BaseURL     string             `json:"base_url"`
	ListenAddr  string             `json:"listen_addr"`
	Executable  string             `json:"executable"`
	Protocols   []ProtocolEndpoint `json:"protocols"`
	Tools       []ToolDoc          `json:"tools"`
	Resources   []ResourceDoc      `json:"resources"`
	Configs     map[string]string  `json:"configs"`
	Examples    map[string]string  `json:"examples"`
	CLIFlags    []string           `json:"cli_flags"`
	FullMarkdown string            `json:"full_markdown"`
}

// MultiProtocolServer serves MCP Streamable HTTP (/mcp), legacy SSE (/sse + /message),
// direct JSON-RPC 2.0 (/jsonrpc), and lightweight REST endpoints on one http.Server.
type MultiProtocolServer struct {
	mu           sync.Mutex
	running      bool
	addr         string
	errMsg       string
	listenPublic bool
	httpSrv      *http.Server
	sseSrv       *server.SSEServer
	streamSrv    *server.StreamableHTTPServer
	ln           net.Listener
}

var mcpHTTPManager = &MultiProtocolServer{}

func configuredListenAddr() (addr string, host string, port int, listenPublic bool) {
	cfg := LoadConfig()
	port = getInt(cfg, "port", 5000)
	if port <= 0 || port > 65535 {
		port = 5000
	}
	listenPublic, _ = cfg["listen_public"].(bool)
	host = "127.0.0.1"
	if listenPublic {
		host = "0.0.0.0"
	}
	addr = fmt.Sprintf("%s:%d", host, port)
	return
}

func displayAddrFromListen(addr string) string {
	if addr == "" {
		return "127.0.0.1:5000"
	}
	if strings.HasPrefix(addr, "0.0.0.0:") {
		return "127.0.0.1:" + strings.TrimPrefix(addr, "0.0.0.0:")
	}
	return addr
}

func isLocalRequestHost(hostHeader string) bool {
	h := strings.TrimSpace(hostHeader)
	if h == "" {
		return true
	}
	if parsedHost, _, err := net.SplitHostPort(h); err == nil {
		h = parsedHost
	}
	h = strings.Trim(strings.ToLower(h), "[]")
	return h == "localhost" || h == "127.0.0.1" || h == "::1"
}

func isLoopbackRemote(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

func configuredAPIToken() string {
	if tok := strings.TrimSpace(os.Getenv("WOS_API_TOKEN")); tok != "" {
		return tok
	}
	return strings.TrimSpace(getStr(LoadConfig(), "api_token"))
}

func isLoopbackOrigin(origin string) bool {
	u, err := url.Parse(strings.TrimSpace(origin))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return false
	}
	host := strings.Trim(strings.ToLower(u.Hostname()), "[]")
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

func isAuthorizedRequest(r *http.Request, expectedToken string) bool {
	if expectedToken == "" {
		return true
	}
	provided := ""
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(auth) > 7 && strings.EqualFold(auth[:7], "Bearer ") {
		provided = strings.TrimSpace(auth[7:])
	}
	if provided == "" {
		provided = strings.TrimSpace(r.Header.Get("X-API-Key"))
	}
	if provided == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(provided), []byte(expectedToken)) == 1
}

func buildMultiProtocolHandler(mcpSrv *server.MCPServer, addr string, listenPublic bool) (http.Handler, *server.SSEServer, *server.StreamableHTTPServer) {
	sseSrv := server.NewSSEServer(
		mcpSrv,
		server.WithSSEEndpoint("/sse"),
		server.WithMessageEndpoint("/message"),
		server.WithKeepAlive(true),
		server.WithKeepAliveInterval(25*time.Second),
	)
	streamSrv := server.NewStreamableHTTPServer(
		mcpSrv,
		server.WithEndpointPath("/mcp"),
		server.WithHeartbeatInterval(25*time.Second),
	)

	guardHandler := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !listenPublic && isLoopbackRemote(r.RemoteAddr) && !isLocalRequestHost(r.Host) {
				http.Error(w, "forbidden host", http.StatusForbidden)
				return
			}
			if strings.EqualFold(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")), "cross-site") {
				http.Error(w, "forbidden cross-site request", http.StatusForbidden)
				return
			}
			origin := strings.TrimSpace(r.Header.Get("Origin"))
			if origin != "" {
				if !isLoopbackOrigin(origin) {
					http.Error(w, "forbidden origin", http.StatusForbidden)
					return
				}
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Set("Vary", "Origin")
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
				w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-API-Key, Mcp-Session-Id, Last-Event-ID")
			}
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			if r.URL.Path != "/health" {
				if tok := configuredAPIToken(); !isAuthorizedRequest(r, tok) {
					w.Header().Set("Content-Type", "application/json; charset=utf-8")
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = io.WriteString(w, `{"error":"unauthorized: valid Bearer token or X-API-Key required"}`)
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
	guard := func(next http.HandlerFunc) http.HandlerFunc {
		return guardHandler(next).ServeHTTP
	}

	writeJSON := func(w http.ResponseWriter, status int, payload any) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(status)
		enc := json.NewEncoder(w)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(payload)
	}

	mux := http.NewServeMux()

	// 1. MCP Streamable HTTP (2025-03-26+ recommended)
	mux.Handle("/mcp", guardHandler(streamSrv))

	// 2. Legacy MCP HTTP+SSE (2024-11-05)
	mux.Handle("/sse", guardHandler(sseSrv.SSEHandler()))
	mux.Handle("/message", guardHandler(sseSrv.MessageHandler()))

	// 3. Direct stateless JSON-RPC 2.0 over HTTP POST
	mux.HandleFunc("/jsonrpc", guard(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "use POST with JSON-RPC 2.0 body"})
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, maxRPCBodyLen+1))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if len(body) > maxRPCBodyLen {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "request body too large"})
			return
		}
		resp := mcpSrv.HandleMessage(r.Context(), json.RawMessage(body))
		if resp == nil {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		writeJSON(w, http.StatusOK, resp)
	}))

	// 4. Lightweight health & discovery endpoints
	mux.HandleFunc("/health", guard(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "GET only"})
			return
		}
		cfg := LoadConfig()
		cnkiMap := getMap(cfg, "cnki_cookies")
		cnkiLID, _ := cnkiMap["LID"].(string)
		cnkiSID, _ := cnkiMap["SID_kns_new"].(string)
		writeJSON(w, http.StatusOK, map[string]any{
			"status":         "ok",
			"name":           appName,
			"server_name":    mcpServerName,
			"version":        appVersion,
			"uptime_seconds": int64(time.Since(serverStartedAt).Seconds()),
			"protocols":      []string{"streamable-http", "sse", "jsonrpc", "rest", "stdio"},
			"wos_logged_in":  getStr(cfg, "wos_sid") != "",
			"cnki_logged_in": cnkiLID != "" && cnkiSID != "",
		})
	}))

	mux.HandleFunc("/api/info", guard(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "GET only"})
			return
		}
		writeJSON(w, http.StatusOK, buildAPIDocsPayloadForRequest(addr, !listenPublic || isLoopbackRemote(r.RemoteAddr)))
	}))

	mux.HandleFunc("/api/docs", guard(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "GET only"})
			return
		}
		doc := buildAPIDocsPayloadForRequest(addr, !listenPublic || isLoopbackRemote(r.RemoteAddr))
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, doc.FullMarkdown)
	}))

	// 5. Lightweight REST endpoints
	mux.HandleFunc("/api/papers", guard(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "GET only"})
			return
		}
		files, err := ListSandboxFiles(r.URL.Query().Get("subfolder"))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"files": files, "count": len(files)})
	}))

	mux.HandleFunc("/api/search", guard(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST only"})
			return
		}
		var req struct {
			Source     string `json:"source"`
			Query      string `json:"query"`
			SearchType string `json:"search_type"`
			Limit      int    `json:"limit"`
			Page       int    `json:"page"`
		}
		rawSearchBody, err := io.ReadAll(io.LimitReader(r.Body, (1<<20)+1))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if len(rawSearchBody) > 1<<20 {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "request body too large"})
			return
		}
		if err := json.Unmarshal(rawSearchBody, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
			return
		}
		if strings.TrimSpace(req.Query) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "query is required"})
			return
		}
		if req.Limit <= 0 {
			req.Limit = 20
		}
		toolName := "search_cnki"
		args := map[string]any{"query": req.Query, "limit": req.Limit}
		if req.Page > 0 {
			args["page"] = req.Page
		}
		if strings.EqualFold(req.Source, "wos") {
			toolName = "search_literature"
		} else if req.SearchType != "" {
			args["search_type"] = req.SearchType
		}
		rpcBody, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "tools/call",
			"params":  map[string]any{"name": toolName, "arguments": args},
		})
		resp := mcpSrv.HandleMessage(r.Context(), rpcBody)
		writeJSON(w, http.StatusOK, resp)
	}))

	// 6. Universal REST-to-MCP tool bridge: POST /api/tools/<tool_name>
	mux.HandleFunc("/api/tools/", guard(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST only"})
			return
		}
		toolName := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/tools/"), "/")
		if toolName == "" || strings.Contains(toolName, "/") {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid or missing tool name"})
			return
		}
		var args map[string]any
		rawBody, err := io.ReadAll(io.LimitReader(r.Body, maxRPCBodyLen+1))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if len(rawBody) > maxRPCBodyLen {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "request body too large"})
			return
		}
		if len(strings.TrimSpace(string(rawBody))) > 0 {
			if err := json.Unmarshal(rawBody, &args); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "arguments must be a JSON object"})
				return
			}
		}
		if args == nil {
			args = map[string]any{}
		}
		rpcBody, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "tools/call",
			"params":  map[string]any{"name": toolName, "arguments": args},
		})
		resp := mcpSrv.HandleMessage(r.Context(), rpcBody)
		writeJSON(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("/", guard(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "GET only"})
			return
		}
		base := "http://" + displayAddrFromListen(addr)
		writeJSON(w, http.StatusOK, map[string]any{
			"name":            appName,
			"version":         appVersion,
			"streamable_http": base + "/mcp",
			"sse":             base + "/sse",
			"jsonrpc":         base + "/jsonrpc",
			"health":          base + "/health",
			"api_info":        base + "/api/info",
			"api_docs":        base + "/api/docs",
			"rest_papers":     base + "/api/papers",
			"rest_search":     base + "/api/search",
			"rest_tools":      base + "/api/tools/{tool_name}",
		})
	}))

	return mux, sseSrv, streamSrv
}

// Start binds the configured port once (no retry spam) and starts serving all protocols.
func (m *MultiProtocolServer) Start() error {
	return m.StartWithAddr("", false, false)
}

func (m *MultiProtocolServer) StartWithAddr(overrideAddr string, overridePublic bool, hasOverride bool) error {
	m.mu.Lock()
	if m.running {
		m.mu.Unlock()
		return nil
	}
	addr, _, _, listenPublic := configuredListenAddr()
	if hasOverride {
		addr = overrideAddr
		listenPublic = overridePublic
	}

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		m.addr = addr
		m.errMsg = err.Error()
		m.running = false
		m.mu.Unlock()
		log.Printf("[HTTP] Failed to listen on %s: %v\n", addr, err)
		emitDesktopEvent("app:status", nil)
		return err
	}
	if strings.HasSuffix(addr, ":0") {
		if bound := ln.Addr().String(); bound != "" {
			addr = bound
		}
	}

	handler, sseSrv, streamSrv := buildMultiProtocolHandler(sharedMCPServer(), addr, listenPublic)
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	m.ln = ln
	m.httpSrv = srv
	m.sseSrv = sseSrv
	m.streamSrv = streamSrv
	m.addr = addr
	m.listenPublic = listenPublic
	m.running = true
	m.errMsg = ""
	m.mu.Unlock()

	base := "http://" + displayAddrFromListen(addr)
	log.Printf("[Server] %s v%s listening on %s (MCP: %s/mcp | SSE: %s/sse | JSON-RPC: %s/jsonrpc | REST: %s/api/info)\n",
		appName, appVersion, addr, base, base, base, base)
	if listenPublic && configuredAPIToken() == "" {
		log.Println("[Security Warning] listen_public=true 但未设置 api_token 或 WOS_API_TOKEN，请勿在不可信网络暴露端口。")
	}

	go func() {
		err := srv.Serve(ln)
		m.mu.Lock()
		if m.httpSrv == srv {
			m.running = false
			if err != nil && !errors.Is(err, http.ErrServerClosed) {
				m.errMsg = err.Error()
				log.Printf("[Server] Stopped with error: %v\n", err)
			} else {
				log.Println("[Server] Stopped cleanly.")
			}
		}
		m.mu.Unlock()
		emitDesktopEvent("app:status", nil)
	}()
	emitDesktopEvent("app:status", nil)
	return nil
}

func (m *MultiProtocolServer) Stop() error {
	m.mu.Lock()
	srv := m.httpSrv
	sseSrv := m.sseSrv
	streamSrv := m.streamSrv
	m.httpSrv = nil
	m.sseSrv = nil
	m.streamSrv = nil
	m.ln = nil
	m.running = false
	m.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if sseSrv != nil {
		_ = sseSrv.Shutdown(ctx)
	}
	if streamSrv != nil {
		_ = streamSrv.Shutdown(ctx)
	}
	if srv != nil {
		return srv.Shutdown(ctx)
	}
	return nil
}

func (m *MultiProtocolServer) Status() (bool, string, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.addr == "" || (!m.running && m.errMsg == "") {
		addr, _, _, _ := configuredListenAddr()
		return m.running, addr, m.errMsg
	}
	return m.running, m.addr, m.errMsg
}

func extractToolDocs(mcpSrv *server.MCPServer) []ToolDoc {
	toolsMap := mcpSrv.ListTools()
	names := make([]string, 0, len(toolsMap))
	for k := range toolsMap {
		names = append(names, k)
	}
	sort.Strings(names)

	out := make([]ToolDoc, 0, len(names))
	for _, name := range names {
		st := toolsMap[name]
		if st == nil {
			continue
		}
		reqSet := map[string]bool{}
		for _, r := range st.Tool.InputSchema.Required {
			reqSet[r] = true
		}
		propNames := make([]string, 0, len(st.Tool.InputSchema.Properties))
		for pk := range st.Tool.InputSchema.Properties {
			propNames = append(propNames, pk)
		}
		sort.Strings(propNames)

		params := make([]ToolParamDoc, 0, len(propNames))
		for _, pk := range propNames {
			raw, ok := st.Tool.InputSchema.Properties[pk].(map[string]any)
			if !ok {
				continue
			}
			typ, _ := raw["type"].(string)
			desc, _ := raw["description"].(string)
			defStr := ""
			if dv, hasDef := raw["default"]; hasDef && dv != nil {
				defStr = fmt.Sprintf("%v", dv)
			}
			params = append(params, ToolParamDoc{
				Name:        pk,
				Type:        typ,
				Required:    reqSet[pk],
				Description: desc,
				Default:     defStr,
			})
		}
		out = append(out, ToolDoc{
			Name:        st.Tool.Name,
			Description: st.Tool.Description,
			Params:      params,
		})
	}
	return out
}

func extractResourceDocs(mcpSrv *server.MCPServer) []ResourceDoc {
	resMap := mcpSrv.ListResources()
	uris := make([]string, 0, len(resMap))
	for k := range resMap {
		uris = append(uris, k)
	}
	sort.Strings(uris)

	out := make([]ResourceDoc, 0, len(uris))
	for _, uri := range uris {
		sr := resMap[uri]
		if sr == nil {
			continue
		}
		out = append(out, ResourceDoc{
			URI:         sr.Resource.URI,
			Name:        sr.Resource.Name,
			MIMEType:    sr.Resource.MIMEType,
			Description: sr.Resource.Description,
		})
	}
	return out
}

func buildAPIDocsPayload(listenAddr string) APIDocsPayload {
	return buildAPIDocsPayloadForRequest(listenAddr, true)
}

func buildAPIDocsPayloadForRequest(listenAddr string, includeExePath bool) APIDocsPayload {
	if listenAddr == "" {
		listenAddr, _, _, _ = configuredListenAddr()
	}
	displayAddr := displayAddrFromListen(listenAddr)
	baseURL := "http://" + displayAddr
	exePath, _ := os.Executable()
	if !includeExePath {
		if base := filepath.Base(exePath); base != "" && base != "." {
			exePath = base
		} else {
			exePath = "njfu wos.exe"
		}
	}
	exeJSONBytes, _ := json.Marshal(exePath)
	exeJSONQuoted := string(exeJSONBytes)

	mcpURL := baseURL + "/mcp"
	sseURL := baseURL + "/sse"
	msgURL := baseURL + "/message"
	rpcURL := baseURL + "/jsonrpc"
	healthURL := baseURL + "/health"
	infoURL := baseURL + "/api/info"
	docsURL := baseURL + "/api/docs"
	papersURL := baseURL + "/api/papers"
	searchURL := baseURL + "/api/search"
	toolsURL := baseURL + "/api/tools/{tool_name}"

	protocols := []ProtocolEndpoint{
		{
			ID:          "streamable-http",
			Name:        "MCP Streamable HTTP",
			Protocol:    "MCP 2025-03-26+",
			Method:      "POST / GET / DELETE",
			URL:         mcpURL,
			Description: "现代 MCP 标准协议（推荐），支持 Antigravity、Claude Code、Codex、Cursor、Cherry Studio",
			Recommended: true,
		},
		{
			ID:          "sse",
			Name:        "MCP Legacy HTTP+SSE",
			Protocol:    "MCP 2024-11-05",
			Method:      "GET /sse + POST /message",
			URL:         sseURL,
			Description: "兼容旧版 SSE 客户端，事件流在 /sse，消息投递在 " + msgURL,
		},
		{
			ID:          "jsonrpc",
			Name:        "JSON-RPC 2.0 HTTP",
			Protocol:    "HTTP JSON-RPC 2.0",
			Method:      "POST",
			URL:         rpcURL,
			Description: "无状态单次 POST 直调，无需建立会话，适合脚本、curl、自动化工作流",
		},
		{
			ID:          "rest-tools",
			Name:        "REST 通用工具桥",
			Protocol:    "REST / JSON",
			Method:      "POST",
			URL:         toolsURL,
			Description: "直接向 /api/tools/<工具名> POST JSON 参数对象即可调用任意 MCP 工具",
		},
		{
			ID:          "rest-search",
			Name:        "REST 文献检索",
			Protocol:    "REST / JSON",
			Method:      "POST",
			URL:         searchURL,
			Description: "入参: {\"source\":\"cnki|wos\",\"query\":\"关键词\",\"search_type\":\"主题\",\"limit\":20,\"page\":1}",
		},
		{
			ID:          "rest-papers",
			Name:        "REST 本地文献库",
			Protocol:    "REST / JSON",
			Method:      "GET",
			URL:         papersURL,
			Description: "列出 download 沙盒中的文件，支持 ?subfolder=子目录",
		},
		{
			ID:          "health",
			Name:        "健康检查",
			Protocol:    "REST / JSON",
			Method:      "GET",
			URL:         healthURL,
			Description: "返回服务状态、运行时长、支持协议及 WoS/CNKI 登录状态（不含密码/Cookie）",
		},
		{
			ID:          "api-info",
			Name:        "结构化接口元数据",
			Protocol:    "REST / JSON",
			Method:      "GET",
			URL:         infoURL,
			Description: "返回完整 JSON 接口文档、客户端配置与实时工具/资源 Schema",
		},
		{
			ID:          "api-docs",
			Name:        "Markdown 接口文档",
			Protocol:    "text/markdown",
			Method:      "GET",
			URL:         docsURL,
			Description: "直接返回可复制或喂给 AI 的完整 Markdown 文档",
		},
		{
			ID:          "stdio",
			Name:        "MCP Stdio 本地管道",
			Protocol:    "MCP stdio",
			Method:      "CLI 参数",
			URL:         fmt.Sprintf(`"%s" --stdio --no-http`, exePath),
			Description: "标准输入输出模式（--no-http 不占用端口，最轻量）",
		},
	}

	configs := map[string]string{
		"streamable_http_url": mcpURL,
		"sse_url":             sseURL,
		"jsonrpc_url":         rpcURL,
		"health_url":          healthURL,
		"docs_url":            docsURL,
		"streamable_http": fmt.Sprintf(`{
  "mcpServers": {
    "njfu-wos": {
      "url": "%s"
    }
  }
}`, mcpURL),
		"sse": fmt.Sprintf(`{
  "mcpServers": {
    "njfu-wos": {
      "serverUrl": "%s"
    }
  }
}`, sseURL),
		"stdio": fmt.Sprintf(`{
  "mcpServers": {
    "njfu-wos": {
      "command": %s,
      "args": ["--stdio", "--no-http"]
    }
  }
}`, exeJSONQuoted),
		"codex_toml": fmt.Sprintf(`[mcp_servers.njfu-wos]
type = "http"
url = "%s"`, mcpURL),
	}

	examples := map[string]string{
		"health": fmt.Sprintf(`curl -s %s`, healthURL),
		"jsonrpc_list": fmt.Sprintf(`curl -s -X POST %s -H "Content-Type: application/json" -d "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/list\",\"params\":{}}"`, rpcURL),
		"rest_search": fmt.Sprintf(`curl -s -X POST %s -H "Content-Type: application/json" -d "{\"source\":\"cnki\",\"query\":\"纳米光子学\",\"limit\":5}"`, searchURL),
		"rest_tool": fmt.Sprintf(`curl -s -X POST %s/format_citation -H "Content-Type: application/json" -d "{\"title\":\"Example\",\"authors\":\"Zhang San\",\"source\":\"Nature\",\"year\":\"2026\"}"`, baseURL+"/api/tools"),
	}

	cliFlags := []string{
		"--stdio    启用 MCP stdio 管道模式（可搭配 --no-http 不监听端口）",
		"--no-http  在 --stdio 模式下禁用 HTTP 监听，最轻量",
		"--headless 无图形界面运行多协议 HTTP 服务（Streamable HTTP + SSE + JSON-RPC + REST）",
		"--port N   临时覆盖监听端口（默认读取 config.json 中 port，缺省 5000）",
		"--version  输出版本号",
	}

	tools := extractToolDocs(sharedMCPServer())
	resources := extractResourceDocs(sharedMCPServer())

	var md strings.Builder
	fmt.Fprintf(&md, "# %s 接口文档（v%s）\n\n", appName, appVersion)
	fmt.Fprintf(&md, "- 服务名称: `%s`\n", mcpServerName)
	fmt.Fprintf(&md, "- 当前监听: `%s`（访问地址 `%s`）\n", listenAddr, baseURL)
	fmt.Fprintf(&md, "- 可执行文件: `%s`\n\n", exePath)

	md.WriteString("## 一、支持协议与端点\n\n")
	md.WriteString("| 名称 | 协议 | 方法 | 地址 / 启动命令 | 说明 |\n")
	md.WriteString("|---|---|---|---|---|\n")
	for _, p := range protocols {
		fmt.Fprintf(&md, "| %s | %s | `%s` | `%s` | %s |\n", p.Name, p.Protocol, p.Method, p.URL, p.Description)
	}

	md.WriteString("\n## 二、客户端接入配置\n\n")
	md.WriteString("### 1. MCP Streamable HTTP（推荐：Antigravity / Claude Code / Cursor / Cherry Studio）\n\n```json\n")
	md.WriteString(configs["streamable_http"])
	md.WriteString("\n```\n\n")
	md.WriteString("### 2. Codex CLI (`~/.codex/config.toml`)\n\n```toml\n")
	md.WriteString(configs["codex_toml"])
	md.WriteString("\n```\n\n")
	md.WriteString("### 3. MCP Stdio 本地无端口模式（Claude Desktop / 轻量集成）\n\n```json\n")
	md.WriteString(configs["stdio"])
	md.WriteString("\n```\n\n")
	md.WriteString("### 4. 旧版 MCP SSE（兼容旧客户端）\n\n```json\n")
	md.WriteString(configs["sse"])
	md.WriteString("\n```\n\n")

	md.WriteString("## 三、命令行参数\n\n```text\n")
	for _, f := range cliFlags {
		md.WriteString(f + "\n")
	}
	md.WriteString("```\n\n")

	md.WriteString("## 四、curl 调用示例\n\n```bash\n")
	md.WriteString("# 健康检查\n" + examples["health"] + "\n\n")
	md.WriteString("# JSON-RPC 获取工具列表\n" + examples["jsonrpc_list"] + "\n\n")
	md.WriteString("# REST 检索知网\n" + examples["rest_search"] + "\n\n")
	md.WriteString("# REST 通用工具调用\n" + examples["rest_tool"] + "\n")
	md.WriteString("```\n\n")

	fmt.Fprintf(&md, "## 五、MCP 工具清单（共 %d 个）\n\n", len(tools))
	for _, t := range tools {
		fmt.Fprintf(&md, "### `%s`\n\n%s\n\n", t.Name, t.Description)
		if len(t.Params) == 0 {
			md.WriteString("无参数。\n\n")
			continue
		}
		md.WriteString("| 参数 | 类型 | 必填 | 默认值 | 说明 |\n")
		md.WriteString("|---|---|---|---|---|\n")
		for _, param := range t.Params {
			req := "否"
			if param.Required {
				req = "是"
			}
			def := param.Default
			if def == "" {
				def = "-"
			}
			desc := strings.ReplaceAll(param.Description, "|", "\\|")
			fmt.Fprintf(&md, "| `%s` | `%s` | %s | `%s` | %s |\n", param.Name, param.Type, req, def, desc)
		}
		md.WriteString("\n")
	}

	fmt.Fprintf(&md, "## 六、MCP 资源清单（共 %d 个）\n\n", len(resources))
	md.WriteString("| URI | 名称 | MIME 类型 |\n")
	md.WriteString("|---|---|---|\n")
	for _, res := range resources {
		fmt.Fprintf(&md, "| `%s` | %s | `%s` |\n", res.URI, res.Name, res.MIMEType)
	}

	return APIDocsPayload{
		AppName:      appName,
		ServerName:   mcpServerName,
		Version:      appVersion,
		BaseURL:      baseURL,
		ListenAddr:   listenAddr,
		Executable:   exePath,
		Protocols:    protocols,
		Tools:        tools,
		Resources:    resources,
		Configs:      configs,
		Examples:     examples,
		CLIFlags:     cliFlags,
		FullMarkdown: md.String(),
	}
}

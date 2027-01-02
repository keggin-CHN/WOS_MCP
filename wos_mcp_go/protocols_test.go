package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMultiProtocolEndpoints(t *testing.T) {
	handler, sseSrv, streamSrv := buildMultiProtocolHandler(sharedMCPServer(), "127.0.0.1:5000", false)
	defer func() {
		_ = sseSrv.Shutdown(t.Context())
		_ = streamSrv.Shutdown(t.Context())
	}()

	// 1. /health
	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("/health expected 200, got %d", rec.Code)
	}
	var health map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &health); err != nil {
		t.Fatalf("/health invalid JSON: %v", err)
	}
	if health["name"] != "njfu wos" {
		t.Fatalf("expected app name 'njfu wos', got %v", health["name"])
	}

	// 2. /api/info
	req = httptest.NewRequest(http.MethodGet, "/api/info", nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/info expected 200, got %d", rec.Code)
	}
	var info APIDocsPayload
	if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil {
		t.Fatalf("/api/info invalid JSON: %v", err)
	}
	if len(info.Tools) != 13 {
		t.Fatalf("expected 13 MCP tools, got %d", len(info.Tools))
	}
	if len(info.Resources) != 2 {
		t.Fatalf("expected 2 MCP resources, got %d", len(info.Resources))
	}
	if !strings.Contains(info.FullMarkdown, "/mcp") || !strings.Contains(info.FullMarkdown, "/jsonrpc") {
		t.Fatalf("expected full markdown docs to list /mcp and /jsonrpc")
	}

	// 3. /api/docs
	req = httptest.NewRequest(http.MethodGet, "/api/docs", nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "# njfu wos 接口文档") {
		t.Fatalf("/api/docs unexpected response: code=%d body=%q", rec.Code, rec.Body.String())
	}

	// 4. /jsonrpc direct POST
	rpcBody := `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`
	req = httptest.NewRequest(http.MethodPost, "/jsonrpc", bytes.NewBufferString(rpcBody))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "search_cnki") {
		t.Fatalf("/jsonrpc unexpected response: code=%d body=%q", rec.Code, rec.Body.String())
	}

	// 5. /api/tools/format_citation REST-to-MCP bridge
	toolBody := `{"title":"Demo","authors":"A. B.","source":"Nature","year":"2026"}`
	req = httptest.NewRequest(http.MethodPost, "/api/tools/format_citation", bytes.NewBufferString(toolBody))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Demo") {
		t.Fatalf("/api/tools/format_citation unexpected response: code=%d body=%q", rec.Code, rec.Body.String())
	}

	// 6. /mcp Streamable HTTP initialize
	initBody := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"test","version":"1.0"}}}`
	req = httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(initBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "njfu-wos") {
		t.Fatalf("/mcp initialize unexpected response: code=%d body=%q", rec.Code, rec.Body.String())
	}

	// 7. Security guards: Host rebinding, cross-origin Origin, loopback Origin, and API token
	req = httptest.NewRequest(http.MethodGet, "/mcp", nil)
	req.RemoteAddr = "127.0.0.1:43210"
	req.Host = "evil.example"
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("/mcp must block non-local Host from loopback, got %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodPost, "/jsonrpc", bytes.NewBufferString(rpcBody))
	req.Header.Set("Origin", "https://evil.example")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin request must be rejected, got %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/health", nil)
	req.Header.Set("Origin", "http://127.0.0.1:3000")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("Access-Control-Allow-Origin") != "http://127.0.0.1:3000" {
		t.Fatalf("loopback Origin should echo ACAO, got code=%d acao=%q", rec.Code, rec.Header().Get("Access-Control-Allow-Origin"))
	}

	t.Setenv("WOS_API_TOKEN", "test-secret-token")
	req = httptest.NewRequest(http.MethodPost, "/jsonrpc", bytes.NewBufferString(rpcBody))
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 when WOS_API_TOKEN is set without header, got %d", rec.Code)
	}
	req = httptest.NewRequest(http.MethodPost, "/jsonrpc", bytes.NewBufferString(rpcBody))
	req.Header.Set("Authorization", "Bearer test-secret-token")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 with valid Bearer token, got %d", rec.Code)
	}
	// /health remains accessible without token.
	req = httptest.NewRequest(http.MethodGet, "/health", nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected /health 200 without token, got %d", rec.Code)
	}

	// Read-only discovery endpoints reject non-GET/HEAD methods.
	for _, path := range []string{"/health", "/api/info", "/api/docs", "/"} {
		req = httptest.NewRequest(http.MethodPost, path, nil)
		req.Header.Set("Authorization", "Bearer test-secret-token")
		rec = httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("POST %s must return 405, got %d", path, rec.Code)
		}
	}

	// Oversized JSON-RPC body returns 413 Request Entity Too Large.
	bigBody := bytes.Repeat([]byte("a"), maxRPCBodyLen+16)
	req = httptest.NewRequest(http.MethodPost, "/jsonrpc", bytes.NewReader(bigBody))
	req.Header.Set("Authorization", "Bearer test-secret-token")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized /jsonrpc body must return 413, got %d", rec.Code)
	}

	// Cross-site browser GET without Origin header must be blocked via Sec-Fetch-Site.
	req = httptest.NewRequest(http.MethodGet, "/api/papers", nil)
	req.Header.Set("Authorization", "Bearer test-secret-token")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("Sec-Fetch-Site: cross-site must be rejected with 403, got %d", rec.Code)
	}

	// Multi-segment /api/tools/a/b returns 400 invalid tool name.
	req = httptest.NewRequest(http.MethodPost, "/api/tools/a/b", bytes.NewBufferString(`{}`))
	req.Header.Set("Authorization", "Bearer test-secret-token")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("multi-segment /api/tools/a/b must return 400, got %d", rec.Code)
	}
}

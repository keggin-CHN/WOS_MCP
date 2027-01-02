package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
)

func TestParseCnkiTotal(t *testing.T) {
	cases := []struct {
		name string
		html string
		want int
	}{
		{"pager em comma", `<span class="pagerTitleCell">共找到<em>1,234</em>条结果</span>`, 1234},
		{"pager wan", `<span class="pagerTitleCell">共找到<em>2.5万</em>条结果</span>`, 25000},
		{"hidden input", `<input type="hidden" id="totalCount" value="876" />`, 876},
		{"empty", `<div>no count</div>`, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := parseCnkiTotal(parseDocString(tc.html))
			if got != tc.want {
				t.Fatalf("got %d, want %d", got, tc.want)
			}
		})
	}
}

func TestCnkiSearchTypeMap(t *testing.T) {
	want := map[string]string{
		"主题":  "SU",
		"篇名":  "TI",
		"关键词": "KY",
		"摘要":  "AB",
		"全文":  "FT",
		"作者":  "AU",
		"机构":  "AF",
	}
	for k, v := range want {
		if cnkiSearchTypeMap[k] != v {
			t.Fatalf("searchType %q mapped to %q, want %q", k, cnkiSearchTypeMap[k], v)
		}
	}
}

func TestSortWosRecordKeysNumeric(t *testing.T) {
	m := map[string]interface{}{"10": nil, "2": nil, "1": nil, "11": nil, "3": nil}
	got := sortWosRecordKeys(m)
	want := []string{"1", "2", "3", "10", "11"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestCnkiTurnPageAndVeriCodeDetection(t *testing.T) {
	html := `<input id="hidTurnPage" type="hidden" value="ABC+123==" />`
	if got := extractCnkiTurnPageToken(parseDocString(html)); got != "ABC+123==" {
		t.Fatalf("unexpected hidTurnPage token: %q", got)
	}
	if !isCnkiVeriCodeHTML(`<div name="vericodeForm"><img src="/kns8s/brief/verifycode?t=1"></div>`) {
		t.Fatal("expected vericodeForm HTML to be detected")
	}
	if isCnkiVeriCodeHTML(`<table class="result-table-list"></table>`) {
		t.Fatal("normal result table must not be flagged as vericodeForm")
	}

	p1 := buildCnkiGridPayload("Q", 1, 20, "")
	if !strings.Contains(p1, "boolSearch=true") || strings.Contains(p1, "turnpage=") {
		t.Fatalf("page 1 payload must use boolSearch=true without turnpage: %s", p1)
	}
	p2 := buildCnkiGridPayload("Q", 2, 20, "ABC+123==")
	if !strings.Contains(p2, "boolSearch=false") || !strings.Contains(p2, "turnpage=ABC%2B123%3D%3D") || !strings.Contains(p2, "curpage=2") {
		t.Fatalf("page 2 payload must use boolSearch=false and escaped turnpage: %s", p2)
	}

	cli := NewCnkiClient()
	cli.cacheTurnPageToken("AU|测试|20", "tok-1")
	if got := cli.getTurnPageToken("AU|测试|20"); got != "tok-1" {
		t.Fatalf("expected cached token tok-1, got %q", got)
	}
	cli.clearTurnPageToken("AU|测试|20")
	if got := cli.getTurnPageToken("AU|测试|20"); got != "" {
		t.Fatalf("expected cleared token, got %q", got)
	}
}

func TestExportFormattingAndDesktopPreviewAndSettingsValidation(t *testing.T) {
	recordsJSON := `[{"title":"Quasi-BIC Study","authors":"Zhang, S; Li, M","source":"Optica","year":"2026","doi":"10.1364/OPTICA.123"}]`
	for _, tc := range []struct {
		format string
		expect string
	}{
		{"bibtex", "@article{paper1_2026"},
		{"ris", "TY  - JOUR"},
		{"csv", `"Zhang, S; Li, M"`},
		{"json", `"Quasi-BIC Study"`},
	} {
		res, err := exportCnkiPapersHandler(context.Background(), toolRequest(map[string]any{
			"papers_json": recordsJSON,
			"format":      tc.format,
		}))
		if err != nil || res.IsError {
			t.Fatalf("export %s failed: err=%v res=%+v", tc.format, err, res)
		}
		tcContent, ok := res.Content[0].(mcp.TextContent)
		if !ok || !strings.Contains(tcContent.Text, tc.expect) {
			t.Fatalf("export %s missing %q in %+v", tc.format, tc.expect, res.Content)
		}
	}

	// Verify formatExportRecords directly across formats.
	recs := []exportPaperRecord{{Title: "Quasi-BIC Study", Authors: "Zhang, S; Li, M", Source: "Optica", Year: "2026", DOI: "10.1364/OPTICA.123"}}
	bib, err := formatExportRecords(recs, "bibtex")
	if err != nil || !strings.Contains(bib, "@article{paper1_2026") || !strings.Contains(bib, "author = {Zhang, S and Li, M}") {
		t.Fatalf("unexpected bibtex output: %v %s", err, bib)
	}
	ris, err := formatExportRecords(recs, "ris")
	if err != nil || !strings.Contains(ris, "AU  - Zhang, S") || !strings.Contains(ris, "AU  - Li, M") {
		t.Fatalf("unexpected ris output: %v %s", err, ris)
	}
	csvOut, err := formatExportRecords(recs, "csv")
	if err != nil || !strings.Contains(csvOut, `"Zhang, S; Li, M"`) {
		t.Fatalf("unexpected csv output: %v %s", err, csvOut)
	}
	if _, err := formatExportRecords(recs, "xml"); err == nil {
		t.Fatal("unsupported export format must fail")
	}

	// Verify DesktopApp.ReadPaperPreview works on .txt even when UI sends startPage=1, endPage=1.
	paperTestEnvironment(t)
	if err := os.WriteFile(filepath.Join(downloadDir, "note.txt"), []byte("纯文本预览正常"), 0600); err != nil {
		t.Fatal(err)
	}
	app := NewDesktopApp()
	preview, err := app.ReadPaperPreview("note.txt", 1, 1, 12000)
	if err != nil {
		t.Fatalf("ReadPaperPreview on .txt failed: %v", err)
	}
	pc, ok := preview.(*PaperContent)
	if !ok || pc.Content != "纯文本预览正常" {
		t.Fatalf("unexpected text preview: %+v", preview)
	}

	// Verify SaveSettings rejects invalid port.
	badRes := app.SaveSettings(SettingsPayload{Port: 0})
	if badRes.OK {
		t.Fatal("SaveSettings must reject port 0")
	}
}

func TestRound2BugFixes(t *testing.T) {
	// 1. sanitizeQuery preserves balanced Boolean parentheses and strips redundant TS=(...) wrapper.
	got, err := sanitizeQuery(`TS=(("bound state*" OR "quasi-BIC*") AND angle)`)
	if err != nil {
		t.Fatalf("sanitizeQuery failed: %v", err)
	}
	if got != `("bound state*" OR "quasi-BIC*") AND angle` {
		t.Fatalf("unexpected sanitized query: %q", got)
	}
	// Unbalanced parentheses are stripped safely instead of producing invalid WoS syntax.
	gotUnbal, err := sanitizeQuery(`("quasi-BIC" AND angle`)
	if err != nil || strings.ContainsAny(gotUnbal, "()") {
		t.Fatalf("expected unbalanced parens stripped, got %q err=%v", gotUnbal, err)
	}

	// 2. cnkiDomains must not contain malformed leading-dot URLs like https://.cnki.net.
	for _, d := range cnkiDomains {
		if strings.Contains(d, "://.") {
			t.Fatalf("malformed host in cnkiDomains: %s", d)
		}
	}

	// 3. extractToolResultText unwraps mcp.TextContent cleanly instead of raw Go struct syntax.
	errRes := mcp.NewToolResultError("自定义错误信息")
	if txt := extractToolResultText(errRes); txt != "自定义错误信息" {
		t.Fatalf("unexpected tool result text: %q", txt)
	}

	// 4. Stale pendingAuth (>15m) expires automatically.
	setPendingAuth(&PendingAuthSession{
		ID:        "expired-1",
		Kind:      ChallengeDynamic,
		CreatedAt: time.Now().Add(-20 * time.Minute),
	})
	if p := getPendingAuth(); p != nil {
		t.Fatalf("expected stale pendingAuth to expire, got %+v", p)
	}

	// 5. casFields only submits checked checkboxes (matches browser HTML form spec).
	formHTML := `<form><input type="checkbox" name="optOut" value="1"/><input type="checkbox" name="consent" value="yes" checked="checked"/></form>`
	fields := casFields(parseDocString(formHTML).Find("form"))
	if fields.Has("optOut") {
		t.Fatalf("unchecked checkbox must not be submitted: %v", fields)
	}
	if fields.Get("consent") != "yes" {
		t.Fatalf("checked checkbox must be submitted, got %v", fields)
	}

	// 6. newUTLSTransport configures idle connection timeouts so one-shot clients don't leak sockets.
	tr := newUTLSTransport()
	if tr.IdleConnTimeout <= 0 || tr.ResponseHeaderTimeout <= 0 {
		t.Fatalf("expected bounded timeouts on newUTLSTransport, got idle=%v resp=%v", tr.IdleConnTimeout, tr.ResponseHeaderTimeout)
	}
}

func TestRound4SecurityAndBugFixes(t *testing.T) {
	// 1. validateDownloadDirPath rejects UNC/SMB/URL paths.
	for _, bad := range []string{`\\attacker\share`, `//attacker/share`, `file:///C:/tmp`, `https://evil.example/a`, ""} {
		if _, err := validateDownloadDirPath(bad); err == nil {
			t.Fatalf("validateDownloadDirPath should reject %q", bad)
		}
	}
	if got, err := validateDownloadDirPath("download"); err != nil || got == "" {
		t.Fatalf("validateDownloadDirPath should accept relative dir, got %q err=%v", got, err)
	}

	// 2. openWithOS rejects relative, UNC, or nonexistent paths.
	if err := openWithOS(`\\attacker\share\doc.pdf`); err == nil {
		t.Fatal("openWithOS must reject UNC path")
	}
	if err := openWithOS("relative/file.pdf"); err == nil {
		t.Fatal("openWithOS must reject relative path")
	}

	// 3. mergeSSOCookies deletion matches /authserver and /authserver/ twins so deleted cookies don't linger.
	existing := []PersistedCookie{{Host: "uia.njfu.edu.cn", Name: "CASTGC", Value: "TGT-1", Path: "/authserver/"}}
	delEv := []trackedCookieEvent{{Cookie: PersistedCookie{Host: "uia.njfu.edu.cn", Name: "CASTGC", Value: "", Path: "/authserver"}, Deleted: true}}
	persisted, _, deleted := mergeSSOCookies(existing, delEv, nil, time.Now().UTC())
	if len(persisted) != 0 || len(deleted) != 1 {
		t.Fatalf("expected /authserver deletion to wipe /authserver/ entry, got persisted=%+v deleted=%v", persisted, deleted)
	}

	// 4. redactURLForLog strips sensitive query strings (e.g. SID=... / ticket=...).
	redacted := redactURLForLog("https://www.webofscience.com/wos/alldb/basic-search?SID=USW2EC0E9A1234567890")
	if strings.Contains(redacted, "USW2EC0E9A1234567890") {
		t.Fatalf("redactURLForLog leaked SID: %s", redacted)
	}

	// 5. search_cnki and list_downloaded_papers return IsError=true on invalid input.
	res, err := searchCnkiHandler(context.Background(), makeCallToolRequest(map[string]any{"query": "   "}))
	if err != nil || !res.IsError {
		t.Fatalf("expected IsError=true for blank search_cnki query, got res=%+v err=%v", res, err)
	}
	res, err = listDownloadedPapersHandler(context.Background(), makeCallToolRequest(map[string]any{"subfolder": "../escape"}))
	if err != nil || !res.IsError {
		t.Fatalf("expected IsError=true for traversal in list_downloaded_papers, got res=%+v err=%v", res, err)
	}

	// 6. SaveSettings does not clear authPaused when credentials didn't change, and stopped Status() picks up new port.
	origCfg, origKey, origDir := ConfigPath, KeyPath, getDownloadDir()
	tmp := t.TempDir()
	ConfigPath = filepath.Join(tmp, "config.json")
	KeyPath = filepath.Join(tmp, "config.key")
	setDownloadDir(filepath.Join(tmp, "download"))
	t.Cleanup(func() {
		ConfigPath, KeyPath = origCfg, origKey
		setDownloadDir(origDir)
		setAuthPaused("")
	})
	cfg := Config{"username": "20230001", "port": 5000}
	SetCredentials(cfg, "20230001", "secret-pw")
	if err := SaveConfig(cfg); err != nil {
		t.Fatalf("SaveConfig failed: %v", err)
	}
	setAuthPaused("waiting for manual 2FA")
	app := NewDesktopApp()
	saveRes := app.SaveSettings(SettingsPayload{Username: "20230001", Port: 5123, DownloadPath: "download"})
	if !saveRes.OK {
		t.Fatalf("SaveSettings failed: %s", saveRes.Message)
	}
	if getAuthPaused() == "" {
		t.Fatal("SaveSettings must not clear authPaused when username/password did not change")
	}
	srv := &MultiProtocolServer{addr: "127.0.0.1:5000", running: false}
	_, addr, _ := srv.Status()
	if addr != "127.0.0.1:5123" {
		t.Fatalf("stopped server Status() must reflect newly configured port 5123, got %s", addr)
	}
}

func TestRound6AdversarialFixes(t *testing.T) {
	// 1. Mixed-slash UNC paths (\/ and /\) must be rejected everywhere.
	for _, unc := range []string{`\\attacker\share`, `//attacker/share`, `\/attacker\share`, `/\attacker\share`} {
		if !isUNCOrDevicePath(unc) {
			t.Fatalf("isUNCOrDevicePath must detect %q", unc)
		}
		if _, err := validateDownloadDirPath(unc); err == nil {
			t.Fatalf("validateDownloadDirPath must reject %q", unc)
		}
		if _, err := resolvePaperPath(unc + `\paper.pdf`); err == nil {
			t.Fatalf("resolvePaperPath must reject mixed-slash UNC %q", unc)
		}
		if err := openWithOS(unc + `\paper.pdf`); err == nil {
			t.Fatalf("openWithOS must reject mixed-slash UNC %q", unc)
		}
	}

	// 2. isAllowedCASFormAction blocks third-party hosts and plain HTTP for uia.njfu.edu.cn.
	if !isAllowedCASFormAction("https://uia.njfu.edu.cn/authserver/login", "https://uia.njfu.edu.cn/authserver/login") {
		t.Fatal("expected https://uia.njfu.edu.cn action to be allowed")
	}
	if isAllowedCASFormAction("https://uia.njfu.edu.cn/authserver/login", "https://evil.example/steal") {
		t.Fatal("third-party form action must be rejected")
	}
	if isAllowedCASFormAction("https://uia.njfu.edu.cn/authserver/login", "http://uia.njfu.edu.cn/authserver/login") {
		t.Fatal("downgraded HTTP action on uia.njfu.edu.cn must be rejected")
	}

	// 3. SSRF IP blocker rejects 0.0.0.0/8, 240.0.0.0/4, and NAT64 64:ff9b::/96.
	for _, ipStr := range []string{"0.0.0.1", "255.255.255.255", "240.0.0.1", "64:ff9b::127.0.0.1"} {
		ip := net.ParseIP(ipStr)
		if !isBlockedDownloadIP(ip) {
			t.Fatalf("expected %s to be blocked by isBlockedDownloadIP", ipStr)
		}
	}

	// 4. BibTeX and RIS export sanitize embedded newlines and braces.
	recs := []exportPaperRecord{{Title: "Line1\nLine2 {Unbalanced", Authors: "Alice\nBob", Source: "J\r\nOpt", Year: "2026"}}
	bib, err := formatExportRecords(recs, "bibtex")
	if err != nil || strings.Contains(bib, "Line1\nLine2") || !strings.Contains(bib, `\{Unbalanced`) {
		t.Fatalf("unexpected sanitized bibtex: %q err=%v", bib, err)
	}
	ris, err := formatExportRecords(recs, "ris")
	if err != nil || strings.Contains(ris, "Line1\nLine2") {
		t.Fatalf("unexpected sanitized ris: %q err=%v", ris, err)
	}

	// 5. runClickWordSolver rejects CLI-flag-like tokens from untrusted remote JSON.
	if _, err := runClickWordSolver([]byte("img"), []string{"--evil"}); err == nil {
		t.Fatal("runClickWordSolver must reject flag-like wordList token")
	}

	// 6. ParseContentDispositionFilename preserves '+' and sanitizeFilename strips control chars.
	if got := ParseContentDispositionFilename(`attachment; filename*=UTF-8''C%2B%2B+Guide.pdf`); got != "C+++Guide.pdf" {
		t.Fatalf("expected literal '+' preserved, got %q", got)
	}
	if got := sanitizeFilename("paper\x00\x0b\x1bname.pdf"); strings.ContainsAny(got, "\x00\x0b\x1b") || got != "paper___name.pdf" {
		t.Fatalf("control chars must be sanitized, got %q", got)
	}

	// 7. decodeBoundedImage rejects oversized PNG dimensions before allocating pixel buffers.
	var fakePNG bytes.Buffer
	fakePNG.Write([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
	_ = binary.Write(&fakePNG, binary.BigEndian, uint32(13))
	fakePNG.WriteString("IHDR")
	_ = binary.Write(&fakePNG, binary.BigEndian, uint32(10000)) // width
	_ = binary.Write(&fakePNG, binary.BigEndian, uint32(10000)) // height
	fakePNG.Write([]byte{8, 2, 0, 0, 0, 0, 0, 0, 0})
	if _, err := decodeBoundedImage(fakePNG.Bytes(), 2048, 1_000_000); err == nil {
		t.Fatal("decodeBoundedImage must reject 10000x10000 PNG bomb")
	}
	if off := solveSliderOffset(nil, image.NewGray(image.Rect(0, 0, 10, 10))); off != 0 {
		t.Fatalf("solveSliderOffset should safely return 0 for nil image, got %d", off)
	}

	// 8. Concurrent UpdateConfig calls must not lose each other's fields.
	origCfg, origKey := ConfigPath, KeyPath
	tmp := t.TempDir()
	ConfigPath = filepath.Join(tmp, "config.json")
	KeyPath = filepath.Join(tmp, "config.key")
	t.Cleanup(func() { ConfigPath, KeyPath = origCfg, origKey })
	if err := SaveConfig(Config{"cnki_cookies": map[string]any{}}); err != nil {
		t.Fatalf("init SaveConfig failed: %v", err)
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_ = UpdateConfig(func(cfg Config) error {
			cfg["wos_sid"] = "SID-CONCURRENT"
			return nil
		})
	}()
	go func() {
		defer wg.Done()
		_ = UpdateConfig(func(cfg Config) error {
			cfg["port"] = 5678
			return nil
		})
	}()
	wg.Wait()
	merged := LoadConfig()
	if getStr(merged, "wos_sid") != "SID-CONCURRENT" || getInt(merged, "port", 0) != 5678 {
		t.Fatalf("concurrent UpdateConfig lost an update: sid=%q port=%d", getStr(merged, "wos_sid"), getInt(merged, "port", 0))
	}

	// 9. buildDownloadCookieHeader overlays live jar cookies even when config.json has empty {}.
	cli := NewCnkiClient()
	u, _ := url.Parse("https://kns.cnki.net")
	cli.session.Jar.SetCookies(u, []*http.Cookie{{Name: "LID", Value: "LIVE-LID-123", Path: "/"}})
	hdr := cli.buildDownloadCookieHeader()
	if !strings.Contains(hdr, "LID=LIVE-LID-123") {
		t.Fatalf("buildDownloadCookieHeader should include live jar LID when disk map is empty, got %q", hdr)
	}

	// 10. isValidDOI rejects path-traversal and whitespace DOIs while accepting standard DOIs.
	if !isValidDOI("10.1038/s41586-020-2649-2") {
		t.Fatal("expected valid DOI to pass isValidDOI")
	}
	for _, badDOI := range []string{"10.1000/../../secret", "10.1000/foo bar", "10.1000/", "10.1000/./a"} {
		if isValidDOI(badDOI) {
			t.Fatalf("isValidDOI must reject %q", badDOI)
		}
	}

	// 11. mergeSSOCookies update removes stale trailing-slash twin so only one CASTGC remains.
	oldCookie := []PersistedCookie{{Host: "uia.njfu.edu.cn", Name: "CASTGC", Value: "OLD", Path: "/authserver/"}}
	newEv := []trackedCookieEvent{{Cookie: PersistedCookie{Host: "uia.njfu.edu.cn", Name: "CASTGC", Value: "NEW", Path: "/authserver"}}}
	updated, _, _ := mergeSSOCookies(oldCookie, newEv, nil, time.Now().UTC())
	if len(updated) != 1 || updated[0].Value != "NEW" {
		t.Fatalf("expected single updated CASTGC=NEW without stale twin, got %+v", updated)
	}

	// 12. CNKI HTTP-200 verify/home and login redirects must surface errors instead of returning 0 results.
	if err := classifyCnkiSearchRedirectError("https://kns.cnki.net/verify/home?captchaType=clickWord"); err == nil {
		t.Fatal("verify/home redirect must return error")
	}
	if err := classifyCnkiSearchRedirectError("https://login.cnki.net/TopLogin/api/loginapi"); err == nil {
		t.Fatal("login.cnki.net redirect must return error")
	}
	if err := classifyCnkiSearchRedirectError("https://kns.cnki.net/kns8s/brief/grid"); err != nil {
		t.Fatalf("normal grid URL should not error: %v", err)
	}

	// 13. getKey must refuse to overwrite a corrupted/unexpected config.key instead of destroying it.
	badKeyDir := t.TempDir()
	badKeyPath := filepath.Join(badKeyDir, "config.key")
	if err := os.WriteFile(badKeyPath, []byte("corrupted-short-key"), 0600); err != nil {
		t.Fatalf("write bad key: %v", err)
	}
	prevKeyPath := KeyPath
	KeyPath = badKeyPath
	t.Cleanup(func() { KeyPath = prevKeyPath })
	if _, err := EncryptSecret("my-secret"); err == nil {
		t.Fatal("EncryptSecret must fail when existing config.key is corrupted rather than overwriting it")
	}
	afterKey, _ := os.ReadFile(badKeyPath)
	if string(afterKey) != "corrupted-short-key" {
		t.Fatalf("existing config.key was overwritten: got %q", string(afterKey))
	}

	// 14. Windows NTFS Alternate Data Streams (e.g. secret.txt:fake.pdf) must be rejected.
	if _, err := resolvePaperPath(`C:\papers\secret.txt:fake.pdf`); err == nil {
		t.Fatal("resolvePaperPath must reject NTFS alternate data stream path")
	}

	// 15. Plaintext http:// downgrade must be rejected in isSSOAutoForm and extractJSRedirect.
	httpSAML := `<form action="http://idp-lib.njfu.edu.cn/idp/profile/SAML2/POST/SSO" method="post"><input type="hidden" name="SAMLResponse" value="x"/></form>`
	if isSSOAutoForm(parseDocString(httpSAML).Find("form"), "https://uia.njfu.edu.cn/authserver/login") {
		t.Fatal("isSSOAutoForm must reject plaintext http:// SAML form action")
	}
	httpRedir := `<script>window.location.href = 'http://uia.njfu.edu.cn/authserver/login';</script>`
	if got := extractJSRedirect("https://idp-lib.njfu.edu.cn/idp/profile", parseDocString(httpRedir)); got != "" {
		t.Fatalf("extractJSRedirect must reject plaintext http:// redirect, got %q", got)
	}

	// 16. sanitizeLocationHeader fixes Clarivate host artifact without corrupting valid query values.
	if got := sanitizeLocationHeader("https://www.webofknowledge.comundefinednull&referrer=TARGET"); got != "https://www.webofknowledge.com/?referrer=TARGET" {
		t.Fatalf("unexpected sanitized Clarivate URL: %q", got)
	}
	if got := sanitizeLocationHeader("https://www.webofscience.com/path?state=undefined_token"); got != "https://www.webofscience.com/path?state=undefined_token" {
		t.Fatalf("sanitizeLocationHeader must not corrupt valid query containing 'undefined': %q", got)
	}

	// 17. sanitizeSandboxPath blocks Windows trailing-space/dot dot-segment traversal variants.
	for _, tricky := range []string{".. ", ".. /secret", "sub/... /x", ". "} {
		if _, err := sanitizeSandboxPath(tricky); err == nil {
			t.Fatalf("sanitizeSandboxPath must reject %q", tricky)
		}
	}

	// 18. parseWosResponse returns error on HTML/WAF non-JSON responses instead of silent 0 results.
	if _, err := parseWosResponse([]byte("<html><body>502 Bad Gateway</body></html>")); err == nil {
		t.Fatal("parseWosResponse must return error on non-JSON HTML response")
	}

	// 19. integerArg and downloadReadOptions treat JSON null for optional fields as omitted.
	if v, err := integerArg(map[string]any{"end_page": nil}, "end_page", 0, 1, 100); err != nil || v != 0 {
		t.Fatalf("integerArg should fall back on nil, got v=%d err=%v", v, err)
	}
	if ext, mc, err := downloadReadOptions(map[string]any{"extract_text": nil, "max_chars": nil}); err != nil || !ext || mc != defaultReadChars {
		t.Fatalf("downloadReadOptions should accept nil optional args, got ext=%v mc=%d err=%v", ext, mc, err)
	}

	// 20. finishWosLogin safely rejects nil resp without panicking.
	wosCli := NewWosLoginClient("u", "p")
	if _, _, err := wosCli.finishWosLogin(nil, "", nil); err == nil {
		t.Fatal("finishWosLogin must return error on nil resp")
	}

	// 21. parseCnkiTotal prefers "共找到 N 条" over leading page number when <em> is absent.
	if got := parseCnkiTotal(parseDocString(`<div class="pagerTitleCell">第 1/100 页，共找到 2,450 条结果</div>`)); got != 2450 {
		t.Fatalf("expected 2450, got %d", got)
	}

	// 22. sanitizeQuery strips unbalanced double quotes while keeping balanced phrases.
	if got, err := sanitizeQuery(`"quasi-BIC" AND "unclosed`); err != nil || strings.Contains(got, `"`) {
		t.Fatalf("unbalanced quotes must be stripped, got %q err=%v", got, err)
	}
	if got, err := sanitizeQuery(`"quasi-BIC" AND angle`); err != nil || got != `"quasi-BIC" AND angle` {
		t.Fatalf("balanced quotes must be preserved, got %q err=%v", got, err)
	}

	// 23. format_citation returns IsError=true when title is missing.
	if res, err := formatCitationHandler(context.Background(), makeCallToolRequest(map[string]any{"title": "   "})); err != nil || !res.IsError {
		t.Fatalf("expected IsError=true for blank title in format_citation, got res=%+v err=%v", res, err)
	}

	// 24. SaveSettings rejects UNC paths in local_pdf_roots.
	app := NewDesktopApp()
	if res := app.SaveSettings(SettingsPayload{Port: 5000, LocalPDFRoots: []string{`\\attacker\share`}}); res.OK {
		t.Fatal("SaveSettings must reject UNC path in local_pdf_roots")
	}

	// 25. LoadConfig accepts Windows Notepad UTF-8 BOM config.json without dropping settings.
	bomDir := t.TempDir()
	prevCfgPath := ConfigPath
	ConfigPath = filepath.Join(bomDir, "config.json")
	t.Cleanup(func() { ConfigPath = prevCfgPath })
	bomJSON := append([]byte{0xef, 0xbb, 0xbf}, []byte(`{"username":"bom_user","port":6123}`)...)
	if err := os.WriteFile(ConfigPath, bomJSON, 0600); err != nil {
		t.Fatalf("write BOM config: %v", err)
	}
	loadedBOM := LoadConfig()
	if getStr(loadedBOM, "username") != "bom_user" || getInt(loadedBOM, "port", 0) != 6123 {
		t.Fatalf("LoadConfig must handle UTF-8 BOM, got %+v", loadedBOM)
	}
}

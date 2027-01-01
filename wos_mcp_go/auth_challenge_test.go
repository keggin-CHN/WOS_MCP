package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestIsCasDynamicCodePage(t *testing.T) {
	html := `<html><body>
		<form id="casDynamicLoginForm" action="/authserver/login?service=https://idp-lib.njfu.edu.cn">
			<input type="text" name="username" value="20230001" />
			<input type="text" name="dynamicCode" value="" />
			<input type="hidden" name="execution" value="e1s2" />
		</form>
	</body></html>`
	doc := parseDocString(html)
	if !isCasDynamicCodePage("https://uia.njfu.edu.cn/authserver/login", doc) {
		t.Fatalf("expected casDynamicLoginForm to be detected as dynamic code page")
	}
	if isCasDynamicCodePage("https://example.com/authserver/login", doc) {
		t.Fatalf("must not treat non-NJFU host as CAS dynamic code page")
	}
}

func TestHasVisibleCaptchaInput(t *testing.T) {
	hiddenHTML := `<form id="fm1">
		<div style="display: none"><input type="text" name="captchaResponse" /></div>
		<input type="hidden" name="captcha" />
	</form>`
	if hasVisibleCaptchaInput(parseDocString(hiddenHTML).Find("form")) {
		t.Fatalf("hidden captcha inputs should not trigger captcha challenge")
	}

	visibleHTML := `<form id="fm1">
		<div><input type="text" name="captchaResponse" /></div>
	</form>`
	if !hasVisibleCaptchaInput(parseDocString(visibleHTML).Find("form")) {
		t.Fatalf("visible captchaResponse input should trigger captcha challenge")
	}
}

func TestCasLoginErrorMessageExtendedSelectors(t *testing.T) {
	html := `<div>
		<span id="dynamicCodeError" style="display:none">should ignore</span>
		<span id="msg1">动态码已过期，请重新获取</span>
	</div>`
	msg := casLoginErrorMessage(parseDocString(html))
	if !strings.Contains(msg, "动态码已过期") {
		t.Fatalf("expected #msg1 error message, got %q", msg)
	}

	html2 := `<div><span id="dynamicCodeError">动态码不正确</span></div>`
	msg2 := casLoginErrorMessage(parseDocString(html2))
	if msg2 != "动态码不正确" {
		t.Fatalf("expected visible #dynamicCodeError, got %q", msg2)
	}
}

func TestExtractJSRedirectHostAllowlist(t *testing.T) {
	allowed := `<script>window.location.href = 'https://uia.njfu.edu.cn/authserver/login?service=abc';</script>`
	got := extractJSRedirect("https://idp-lib.njfu.edu.cn/idp/profile", parseDocString(allowed))
	if got != "https://uia.njfu.edu.cn/authserver/login?service=abc" {
		t.Fatalf("unexpected redirect target: %q", got)
	}

	blocked := `<script>window.location.href = 'https://evil.example/phish';</script>`
	if got := extractJSRedirect("https://uia.njfu.edu.cn/authserver/login", parseDocString(blocked)); got != "" {
		t.Fatalf("expected untrusted redirect to be rejected, got %q", got)
	}

	meta := `<meta http-equiv="refresh" content="0;url=/Shibboleth.sso/Login" />`
	if got := extractJSRedirect("https://fsso.cnki.net/secure/default.aspx", parseDocString(meta)); got != "https://fsso.cnki.net/Shibboleth.sso/Login" {
		t.Fatalf("unexpected meta refresh target: %q", got)
	}
}

func TestDashboardDataBucketing(t *testing.T) {
	cst := time.FixedZone("CST", 8*3600)
	now := time.Date(2027, 1, 1, 19, 30, 0, 0, cst)

	activityMu.Lock()
	origLoaded, origEntries := activityLoaded, activityEntries
	activityLoaded = true
	activityEntries = []ActivityEntry{
		// 2027-01-01 00:30 CST (previous UTC day!) must land in 01/01 bucket.
		{UnixMS: time.Date(2027, 1, 1, 0, 30, 0, 0, cst).UnixMilli(), Type: "search", Status: "ok"},
		// 2026-12-31 23:30 CST must land in 12/31 bucket.
		{UnixMS: time.Date(2026, 12, 31, 23, 30, 0, 0, cst).UnixMilli(), Type: "search", Status: "ok"},
	}
	activityMu.Unlock()
	defer func() {
		activityMu.Lock()
		activityLoaded = origLoaded
		activityEntries = origEntries
		activityMu.Unlock()
	}()

	d := buildDashboardDataAt("7d", now)
	if len(d.BarData) != 7 || len(d.LineData) != 7 {
		t.Fatalf("expected 7 buckets for 7d, got bar=%d line=%d", len(d.BarData), len(d.LineData))
	}
	if d.BarData[5].Label != "12/31" || d.BarData[5].Value != 1 {
		t.Fatalf("expected 12/31 bucket count=1, got %+v", d.BarData[5])
	}
	if d.BarData[6].Label != "01/01" || d.BarData[6].Value != 1 {
		t.Fatalf("expected 01/01 bucket count=1 (local midnight, not UTC), got %+v", d.BarData[6])
	}

	d30 := buildDashboardDataAt("30d", now)
	if d30.Range != "30d" || len(d30.BarData) != 30 {
		t.Fatalf("expected 30 daily buckets for 30d, got range=%s bar=%d", d30.Range, len(d30.BarData))
	}
	if d30.BarData[28].Label != "12/31" || d30.BarData[28].Value != 1 {
		t.Fatalf("expected 30d 12/31 daily bucket count=1, got %+v", d30.BarData[28])
	}
	if d30.BarData[29].Label != "01/01" || d30.BarData[29].Value != 1 {
		t.Fatalf("expected 30d 01/01 daily bucket count=1, got %+v", d30.BarData[29])
	}
	if d30.LineData[len(d30.LineData)-1].Label != "01/01" {
		t.Fatalf("expected 30d last line bucket to end on 01/01, got %+v", d30.LineData[len(d30.LineData)-1])
	}

	d90 := buildDashboardDataAt("90d", now)
	if len(d90.BarData) != 12 || d90.BarData[len(d90.BarData)-1].Label != "01/01" || d90.LineData[len(d90.LineData)-1].Label != "01/01" {
		t.Fatalf("expected 90d charts to end on 01/01, got bar=%+v line=%+v", d90.BarData[len(d90.BarData)-1], d90.LineData[len(d90.LineData)-1])
	}
}

func TestIsCasDeviceTrustPage(t *testing.T) {
	html := `<html><body>
		<div>检测到新的登录设备</div>
		<form action="/authserver/login">
			<input type="hidden" name="execution" value="e1s3" />
			<input type="hidden" name="_eventId" value="trustDevice" />
		</form>
	</body></html>`
	if !isCasDeviceTrustPage("https://uia.njfu.edu.cn/authserver/login", html, parseDocString(html)) {
		t.Fatalf("expected device trust view to be detected")
	}
	// Initial login page that only loads deviceTrust.js must not trigger device trust prompt.
	loginHTML := `<html><head><script src="/authserver/js/common/deviceTrust.js"></script></head><body>
		<form id="fm1" action="/authserver/login">
			<input name="username" /><input type="password" name="password" /><input type="hidden" name="execution" value="e1s1" />
		</form>
	</body></html>`
	if isCasDeviceTrustPage("https://uia.njfu.edu.cn/authserver/login", loginHTML, parseDocString(loginHTML)) {
		t.Fatalf("initial CAS login page must not be misclassified as device trust view")
	}
}

func TestIsSSOAutoFormBlocksBareCASExecution(t *testing.T) {
	casFormHTML := `<form id="credential" action="/authserver/login" method="post">
		<input type="hidden" name="execution" value="e1s3" />
		<input type="hidden" name="_eventId" value="checkCaptchaSubmit" />
	</form>`
	doc := parseDocString(casFormHTML)
	if isSSOAutoForm(doc.Find("form"), "https://uia.njfu.edu.cn/authserver/login") {
		t.Fatalf("bare execution form on uia.njfu.edu.cn must NOT auto-submit")
	}

	samlFormHTML := `<form action="https://idp-lib.njfu.edu.cn/idp/profile/SAML2/POST/SSO" method="post">
		<input type="hidden" name="SAMLRequest" value="abc" />
	</form>`
	if !isSSOAutoForm(parseDocString(samlFormHTML).Find("form"), "https://www.webofknowledge.com") {
		t.Fatalf("SAMLRequest form should remain auto-submittable")
	}
}

func TestDescribeCASPageForLogRedactsSecrets(t *testing.T) {
	html := `<html><head><title>新验证页面</title></head><body>
		<form id="verifyForm" action="/authserver/login?service=secret">
			<input type="hidden" name="execution" value="SUPER_SECRET_JWT_12345" />
			<input type="password" name="password" value="MY_PASSWORD_999" />
			<input type="hidden" name="_eventId" value="verifyNext" />
		</form>
	</body></html>`
	diag := describeCASPageForLog("https://uia.njfu.edu.cn/authserver/login", parseDocString(html))
	if strings.Contains(diag, "SUPER_SECRET_JWT_12345") || strings.Contains(diag, "MY_PASSWORD_999") {
		t.Fatalf("diagnostics must not leak secrets: %s", diag)
	}
	if !strings.Contains(diag, "_eventId:hidden=verifyNext") || !strings.Contains(diag, "title=新验证页面") {
		t.Fatalf("expected title and _eventId in diagnostics, got: %s", diag)
	}
}

func TestIsCasDoubleSubmitSmsCodePage(t *testing.T) {
	html := `<html><head><title>统一身份认证平台</title></head><body>
		<form id="fm1" action="/authserver/login" method="post">
			<input type="text" name="phone" value="138****1234" />
			<input type="text" name="username" value="20230001" />
			<input type="text" name="smsCode" value="" />
			<input type="hidden" name="execution" value="e1s3" />
			<input type="hidden" name="_eventId" value="doubleSubmit" />
			<input type="hidden" name="loginType" value="1" />
			<input type="hidden" name="type" value="1" />
		</form>
		<script>
			$.post(contextPath + "/smsLogin/sendSms", { request_username: phone });
			$.post(contextPath + "/smsLogin/sendSms_double", { request_username: username, type: "1" });
		</script>
	</body></html>`
	doc := parseDocString(html)
	if !isCasDynamicCodePage("https://uia.njfu.edu.cn/authserver/login", doc) {
		t.Fatalf("expected doubleSubmit smsCode form to be detected as dynamic code challenge")
	}
	client := NewWosLoginClient("20230001", "pw")
	p := buildDynamicPending(client, "https://uia.njfu.edu.cn/authserver/login", doc)
	if p.CodeField != "smsCode" || p.EventID != "doubleSubmit" || p.Phone != "138****1234" || p.DoubleType != "1" {
		t.Fatalf("unexpected pending doubleSubmit metadata: field=%s event=%s phone=%s type=%s", p.CodeField, p.EventID, p.Phone, p.DoubleType)
	}
	if p.SendURL != "https://uia.njfu.edu.cn/authserver/smsLogin/sendSms_double" {
		t.Fatalf("expected sendSms_double endpoint, got: %q", p.SendURL)
	}
}

func TestExtractDoubleAuthSendURLSkipsLoginTabSendSms(t *testing.T) {
	html := `<html><body>
		<form id="fm1" action="/authserver/login" method="post">
			<input type="text" name="smsCode" value="" />
			<input type="hidden" name="execution" value="e1s2" />
			<input type="hidden" name="_eventId" value="doubleSubmit" />
		</form>
		<script>
			$.post(contextPath + "/smsLogin/sendSms", { request_username: phone });
		</script>
	</body></html>`
	doc := parseDocString(html)
	client := NewWosLoginClient("20230001", "pw")
	p := buildDynamicPending(client, "https://uia.njfu.edu.cn/authserver/login", doc)
	if p.SendURL != "https://uia.njfu.edu.cn/authserver/smsLogin/sendSms_double" {
		t.Fatalf("must fallback to sendSms_double instead of /smsLogin/sendSms, got: %q", p.SendURL)
	}
}

func TestSSOCookieCaptureAndRestorePreservesSubpathAndMetadata(t *testing.T) {
	origConfigPath := ConfigPath
	origKeyPath := KeyPath
	defer func() {
		ConfigPath = origConfigPath
		KeyPath = origKeyPath
		clearSharedSSOCookies()
	}()

	tmpDir := t.TempDir()
	ConfigPath = filepath.Join(tmpDir, "config.json")
	KeyPath = filepath.Join(tmpDir, "config.key")
	clearSharedSSOCookies()

	// Seed legacy flat uia_cookies to verify backward-compatible migration.
	if err := SaveConfig(Config{
		"uia_cookies": map[string]interface{}{"casvfy": "legacy-uuid-value"},
	}); err != nil {
		t.Fatalf("seed config failed: %v", err)
	}

	jar, err := newCookieJar()
	if err != nil {
		t.Fatalf("newCookieJar failed: %v", err)
	}
	tracker := newSSOCookieTracker()
	loginURL, _ := url.Parse("https://uia.njfu.edu.cn/authserver/login")
	exp := time.Now().UTC().Add(7 * 24 * time.Hour).Truncate(time.Second)

	resp := &http.Response{
		Header: http.Header{
			"Set-Cookie": []string{
				"CASTGC=TGT-SECRET-VALUE; Path=/authserver/; Secure; HttpOnly; Max-Age=604800",
				"SESSION=EPHEMERAL-SESSION; Path=/authserver/; HttpOnly",
			},
		},
	}
	req := &http.Request{Method: http.MethodPost, URL: loginURL}
	tracker.recordResponse(req, resp)
	jar.SetCookies(loginURL, resp.Cookies())

	idpURL, _ := url.Parse("https://idp-lib.njfu.edu.cn/idp/profile/SAML2/POST/SSO")
	idpResp := &http.Response{
		Header: http.Header{
			"Set-Cookie": []string{
				"__Host-shib_idp_session=SHIB-SECRET; Path=/; Secure; HttpOnly; Expires=" + exp.Format(http.TimeFormat),
			},
		},
	}
	idpReq := &http.Request{Method: http.MethodPost, URL: idpURL}
	tracker.recordResponse(idpReq, idpResp)
	jar.SetCookies(idpURL, idpResp.Cookies())

	captureSSOCookiesWithTracker(jar, tracker)

	// Verify redacted summary never leaks cookie values.
	cfg := LoadConfig()
	active, expired := loadPersistedSSOCookies(cfg, time.Now().UTC())
	if len(expired) != 0 {
		t.Fatalf("expected 0 expired cookies, got %d", len(expired))
	}
	summary := formatCookieSummary(active)
	if strings.Contains(summary, "TGT-SECRET-VALUE") || strings.Contains(summary, "SHIB-SECRET") || strings.Contains(summary, "legacy-uuid-value") {
		t.Fatalf("summary must never contain cookie values: %s", summary)
	}
	if !strings.Contains(summary, "uia.njfu.edu.cn/authserver/ CASTGC(") {
		t.Fatalf("expected CASTGC with /authserver/ path in summary, got: %s", summary)
	}
	if strings.Contains(summary, "SESSION(") {
		t.Fatalf("transient SESSION cookie must not be persisted to disk: %s", summary)
	}

	// Simulate app restart (clear in-memory cache and restore into a brand-new jar).
	clearSharedSSOCookies()
	jar2, _ := newCookieJar()
	injectSharedSSOCookies(jar2)

	rootCookies := jar2.Cookies(&url.URL{Scheme: "https", Host: "uia.njfu.edu.cn", Path: "/"})
	for _, ck := range rootCookies {
		if ck.Name == "CASTGC" {
			t.Fatalf("CASTGC must stay scoped to /authserver/, not root /")
		}
	}
	authCookies := jar2.Cookies(&url.URL{Scheme: "https", Host: "uia.njfu.edu.cn", Path: "/authserver/login"})
	foundCASTGC, foundCasvfy := false, false
	for _, ck := range authCookies {
		if ck.Name == "CASTGC" && ck.Value == "TGT-SECRET-VALUE" {
			foundCASTGC = true
		}
		if ck.Name == "casvfy" && ck.Value == "legacy-uuid-value" {
			foundCasvfy = true
		}
	}
	if !foundCASTGC || !foundCasvfy {
		t.Fatalf("expected both CASTGC and migrated casvfy on /authserver/login, got CASTGC=%v casvfy=%v", foundCASTGC, foundCasvfy)
	}

	// Subsequent capture with only IdP cookies must NOT wipe persisted CASTGC.
	jar3, _ := newCookieJar()
	idpOnlyTracker := newSSOCookieTracker()
	captureSSOCookiesWithTracker(jar3, idpOnlyTracker)
	activeAfter, _ := loadPersistedSSOCookies(LoadConfig(), time.Now().UTC())
	stillHasCASTGC := false
	for _, pc := range activeAfter {
		if pc.Name == "CASTGC" && pc.Path == "/authserver/" {
			stillHasCASTGC = true
		}
	}
	if !stillHasCASTGC {
		t.Fatalf("subsequent capture must merge instead of wiping persisted CASTGC")
	}

	// Explicit server deletion (Max-Age=-1) must remove CASTGC.
	delTracker := newSSOCookieTracker()
	delResp := &http.Response{
		Header: http.Header{
			"Set-Cookie": []string{"CASTGC=; Path=/authserver/; Max-Age=-1"},
		},
	}
	delTracker.recordResponse(req, delResp)
	captureSSOCookiesWithTracker(jar3, delTracker)
	activeAfterDel, _ := loadPersistedSSOCookies(LoadConfig(), time.Now().UTC())
	for _, pc := range activeAfterDel {
		if pc.Name == "CASTGC" {
			t.Fatalf("explicitly deleted CASTGC must be removed from persisted sso_cookies")
		}
	}
}

func TestSubmitDynamicCodeDoubleSubmitIncludesRememberMe(t *testing.T) {
	var gotForm url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("ParseForm failed: %v", err)
		}
		gotForm = r.PostForm
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><body>done</body></html>`))
	}))
	defer srv.Close()

	jar, _ := newCookieJar()
	client := &WosLoginClient{
		client:   &http.Client{Jar: jar},
		username: "20230001",
		password: "pw",
		service:  "wos",
	}
	pending := &PendingAuthSession{
		Service:    "wos",
		Client:     client,
		Kind:       ChallengeDynamic,
		PageURL:    srv.URL + "/authserver/login",
		FormAction: srv.URL + "/authserver/login",
		Execution:  "e1s3",
		CodeField:  "smsCode",
		EventID:    "doubleSubmit",
		Phone:      "138****1234",
		DoubleType: "1",
		Fields:     url.Values{},
	}

	_, _, _, err := submitDynamicCodeResponse(pending, "123456")
	if err != nil {
		t.Fatalf("submitDynamicCodeResponse failed: %v", err)
	}
	if gotForm.Get("rememberMe") != "true" || gotForm.Get("rmShown") != "1" {
		t.Fatalf("doubleSubmit must send rememberMe=true and rmShown=1, got %v", gotForm)
	}
	if gotForm.Get("_eventId") != "doubleSubmit" || gotForm.Get("smsCode") != "123456" || gotForm.Get("loginType") != "2" {
		t.Fatalf("doubleSubmit contract fields mismatch: %v", gotForm)
	}
}

func TestOpenLogFileAtAppendsAndRotates(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "debug.log")

	f1 := openLogFileAt([]string{logPath}, 64)
	if f1 == nil {
		t.Fatal("expected first log file")
	}
	_, _ = f1.WriteString("first-line\n")
	f1.Close()

	f2 := openLogFileAt([]string{logPath}, 64)
	if f2 == nil {
		t.Fatal("expected second log file")
	}
	_, _ = f2.WriteString("second-line\n")
	f2.Close()

	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read log failed: %v", err)
	}
	if !strings.Contains(string(raw), "first-line") || !strings.Contains(string(raw), "second-line") {
		t.Fatalf("expected append behavior, got: %q", string(raw))
	}

	// Exceed maxBytes and confirm rotation to .old.
	if err := os.WriteFile(logPath, []byte(strings.Repeat("x", 100)), 0644); err != nil {
		t.Fatalf("write oversized log failed: %v", err)
	}
	f3 := openLogFileAt([]string{logPath}, 64)
	if f3 == nil {
		t.Fatal("expected rotated log file")
	}
	_, _ = f3.WriteString("after-rotate\n")
	f3.Close()

	if _, err := os.Stat(logPath + ".old"); err != nil {
		t.Fatalf("expected rotated .old file: %v", err)
	}
	afterRaw, _ := os.ReadFile(logPath)
	if string(afterRaw) != "after-rotate\n" {
		t.Fatalf("expected fresh file after rotation, got: %q", string(afterRaw))
	}
}

package main

import (
	"strings"
	"testing"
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
	d := BuildDashboardData("7d")
	if len(d.BarData) != 7 || len(d.LineData) != 7 {
		t.Fatalf("expected 7 buckets for 7d, got bar=%d line=%d", len(d.BarData), len(d.LineData))
	}
	d30 := BuildDashboardData("30d")
	if d30.Range != "30d" || len(d30.BarData) != 10 {
		t.Fatalf("expected 10 buckets for 30d, got range=%s bar=%d", d30.Range, len(d30.BarData))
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

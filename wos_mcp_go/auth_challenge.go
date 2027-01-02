package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/PuerkitoBio/goquery"
)

const (
	ChallengeNone        = "none"
	ChallengeDynamic     = "dynamic_code"
	ChallengeCaptcha     = "captcha"
	ChallengeDeviceTrust = "device_trust"
	ChallengeCredError   = "credentials_error"
)

// AuthChallenge describes an interactive verification step required by NJFU CAS.
type AuthChallenge struct {
	ID              string `json:"id"`
	Service         string `json:"service"` // "wos", "cnki", or "all"
	Kind            string `json:"kind"`    // "none", "dynamic_code", "captcha", "device_trust"
	Message         string `json:"message"`
	Execution       string `json:"execution,omitempty"`
	CaptchaImageB64 string `json:"captcha_image,omitempty"`
	DynamicSent     bool   `json:"dynamic_sent"`
	DynamicHint     string `json:"dynamic_hint,omitempty"`
	CodeField       string `json:"code_field,omitempty"`
	EventID         string `json:"event_id,omitempty"`
	Phone           string `json:"phone,omitempty"`
	NeedPhoneInput  bool   `json:"need_phone_input,omitempty"`
	SendURL         string `json:"send_url,omitempty"`
	PageURL         string `json:"page_url,omitempty"`
	UpdatedAt       string `json:"updated_at"`
}

// PendingAuthSession stores the live HTTP session waiting for user input.
type PendingAuthSession struct {
	mu           sync.Mutex
	ID           string
	Service      string // current service being authenticated ("wos" or "cnki")
	ContinueAll  bool   // whether to proceed to CNKI after WoS succeeds
	Client       *WosLoginClient
	CnkiClient   *CnkiClient
	Kind         string
	PageURL      string
	FormAction   string
	Execution    string
	Salt         string
	CodeField    string
	EventID      string
	Phone        string
	DoubleType   string
	SendURL      string
	SendParams   map[string]string
	Fields       url.Values
	DynamicSent  bool
	DynamicHint  string
	Message      string
	CaptchaImage string
	CreatedAt    time.Time
}

// AuthChallengeError is returned by pure-protocol SSO when CAS requests an
// interactive verification step (SMS/WeChat/CPDaily dynamic code, captcha, or device trust).
type AuthChallengeError struct {
	Pending *PendingAuthSession
}

func (e *AuthChallengeError) Error() string {
	if e == nil || e.Pending == nil {
		return "统一认证需要人工验证"
	}
	if e.Pending.Message != "" {
		return e.Pending.Message
	}
	switch e.Pending.Kind {
	case ChallengeDynamic:
		return "统一认证需要手机/企业微信动态验证码（二次认证）"
	case ChallengeCaptcha:
		return "统一认证需要输入图形验证码"
	case ChallengeDeviceTrust:
		return "检测到新的登录设备，请选择「设为可信任设备」或「仅登录一次」"
	default:
		return "统一认证需要人工验证"
	}
}

var (
	pendingAuthMu sync.Mutex
	pendingAuth   *PendingAuthSession

	// authPausedReason prevents background maintainer from hammering CAS when
	// user interaction or credential correction is required.
	authPausedMu     sync.Mutex
	authPausedReason string

	// sharedSSOCookies stores CAS/IdP cookies obtained in the latest successful
	// login (including full Path/Domain/Expires metadata) so the second service
	// (e.g. CNKI after WoS) can reuse CASTGC and IdP sessions silently.
	sharedSSOMu      sync.Mutex
	sharedSSOCookies []PersistedCookie
	sharedSSOAt      time.Time

	jsRedirectRe  = regexp.MustCompile(`(?:(?:window|top|self)\.)?location(?:\.href)?\s*=\s*['"]([^'"]+)['"]|(?:(?:window|top|self)\.)?location\.(?:replace|assign)\(\s*['"]([^'"]+)['"]`)
	metaRefreshRe = regexp.MustCompile(`(?i)url\s*=\s*([^"';\s]+)`)
)

func setAuthPaused(reason string) {
	authPausedMu.Lock()
	authPausedReason = reason
	authPausedMu.Unlock()
}

func getAuthPaused() string {
	authPausedMu.Lock()
	defer authPausedMu.Unlock()
	return authPausedReason
}

func clearPendingAuth() {
	pendingAuthMu.Lock()
	old := pendingAuth
	pendingAuth = nil
	pendingAuthMu.Unlock()
	if old != nil {
		if old.Client != nil && old.Client.client != nil {
			old.Client.client.CloseIdleConnections()
		}
		if old.CnkiClient != nil && old.CnkiClient.session != nil && old.CnkiClient != cnkiClient {
			old.CnkiClient.session.CloseIdleConnections()
		}
	}
}

func setPendingAuth(p *PendingAuthSession) {
	pendingAuthMu.Lock()
	pendingAuth = p
	pendingAuthMu.Unlock()
	if p != nil {
		setAuthPaused(p.Message)
	}
}

const pendingAuthTTL = 15 * time.Minute

func getPendingAuth() *PendingAuthSession {
	pendingAuthMu.Lock()
	defer pendingAuthMu.Unlock()
	if pendingAuth != nil && !pendingAuth.CreatedAt.IsZero() && time.Since(pendingAuth.CreatedAt) > pendingAuthTTL {
		pendingAuth = nil
	}
	return pendingAuth
}

func (p *PendingAuthSession) ToPublic() *AuthChallenge {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	svc := p.Service
	if p.ContinueAll {
		svc = "all"
	}
	needPhone := false
	return &AuthChallenge{
		ID:              p.ID,
		Service:         svc,
		Kind:            p.Kind,
		Message:         p.Message,
		Execution:       p.Execution,
		CaptchaImageB64: p.CaptchaImage,
		DynamicSent:     p.DynamicSent,
		DynamicHint:     p.DynamicHint,
		CodeField:       p.CodeField,
		EventID:         p.EventID,
		Phone:           p.Phone,
		NeedPhoneInput:  needPhone,
		SendURL:         p.SendURL,
		PageURL:         p.PageURL,
		UpdatedAt:       time.Now().Format("2006-01-02 15:04:05"),
	}
}

// PersistedCookie stores an SSO cookie together with its RFC 6265 metadata so
// cookies scoped to sub-paths such as /authserver/ survive restarts intact.
type PersistedCookie struct {
	Host      string `json:"host"`
	Name      string `json:"name"`
	Value     string `json:"value"`
	Domain    string `json:"domain,omitempty"`
	Path      string `json:"path"`
	ExpiresAt string `json:"expires_at,omitempty"` // RFC3339 UTC; empty means session cookie
	Secure    bool   `json:"secure,omitempty"`
	HttpOnly  bool   `json:"http_only,omitempty"`
}

func (pc PersistedCookie) key() string {
	return strings.ToLower(pc.Host) + "|" + normalizeCookiePath(pc.Path) + "|" + pc.Name
}

func (pc PersistedCookie) isExpired(now time.Time) bool {
	if pc.ExpiresAt == "" {
		return false
	}
	exp, err := time.Parse(time.RFC3339, pc.ExpiresAt)
	if err != nil {
		return false
	}
	return !exp.After(now)
}

func (pc PersistedCookie) toHTTPCookie() *http.Cookie {
	p := normalizeCookiePath(pc.Path)
	ck := &http.Cookie{
		Name:     pc.Name,
		Value:    pc.Value,
		Path:     p,
		Secure:   pc.Secure,
		HttpOnly: pc.HttpOnly,
	}
	if pc.Domain != "" && !strings.HasPrefix(pc.Name, "__Host-") {
		ck.Domain = pc.Domain
	}
	if strings.HasPrefix(pc.Name, "__Host-") {
		ck.Domain = ""
		ck.Path = "/"
		ck.Secure = true
	}
	if pc.ExpiresAt != "" {
		if exp, err := time.Parse(time.RFC3339, pc.ExpiresAt); err == nil {
			ck.Expires = exp
		}
	}
	return ck
}

func normalizeCookiePath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return "/"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return p
}

func sameCookiePathIgnoreTrailingSlash(a, b string) bool {
	na := strings.TrimRight(normalizeCookiePath(a), "/")
	nb := strings.TrimRight(normalizeCookiePath(b), "/")
	return na == nb
}

// defaultCookiePath mirrors RFC 6265 §5.1.4 default-path computation.
func defaultCookiePath(reqPath string) string {
	if reqPath == "" || !strings.HasPrefix(reqPath, "/") {
		return "/"
	}
	if strings.Count(reqPath, "/") <= 1 {
		return "/"
	}
	idx := strings.LastIndex(reqPath, "/")
	if idx <= 0 {
		return "/"
	}
	return reqPath[:idx]
}

func isTrackedSSOHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	return h == "uia.njfu.edu.cn" || h == "idp-lib.njfu.edu.cn"
}

func isTransientSessionCookie(name, expiresAt string) bool {
	if expiresAt != "" {
		return false
	}
	switch strings.ToUpper(name) {
	case "SESSION", "JSESSIONID":
		return true
	default:
		return false
	}
}

type trackedCookieEvent struct {
	Cookie  PersistedCookie
	Deleted bool
}

// ssoCookieTracker records Set-Cookie metadata (Path, Domain, Expires, flags)
// from uia.njfu.edu.cn and idp-lib.njfu.edu.cn because Go's cookiejar.Cookies
// strips all attributes other than Name and Value.
type ssoCookieTracker struct {
	mu      sync.Mutex
	records map[string]trackedCookieEvent
}

func newSSOCookieTracker() *ssoCookieTracker {
	return &ssoCookieTracker{records: make(map[string]trackedCookieEvent)}
}

func (t *ssoCookieTracker) recordResponse(req *http.Request, resp *http.Response) {
	if t == nil || req == nil || resp == nil || req.URL == nil {
		return
	}
	host := strings.ToLower(req.URL.Hostname())
	if !isTrackedSSOHost(host) {
		return
	}
	cookies := resp.Cookies()
	if len(cookies) == 0 {
		return
	}
	now := time.Now().UTC()
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, ck := range cookies {
		if ck == nil || ck.Name == "" {
			continue
		}
		path := strings.TrimSpace(ck.Path)
		if path == "" {
			path = defaultCookiePath(req.URL.Path)
		}
		path = normalizeCookiePath(path)

		deleted := ck.Value == "" || ck.MaxAge < 0
		expiresAt := ""
		if ck.MaxAge > 0 {
			expiresAt = now.Add(time.Duration(ck.MaxAge) * time.Second).Format(time.RFC3339)
		} else if !ck.Expires.IsZero() {
			if !ck.Expires.After(now) {
				deleted = true
			} else {
				expiresAt = ck.Expires.UTC().Format(time.RFC3339)
			}
		}

		pc := PersistedCookie{
			Host:      host,
			Name:      ck.Name,
			Value:     ck.Value,
			Domain:    ck.Domain,
			Path:      path,
			ExpiresAt: expiresAt,
			Secure:    ck.Secure,
			HttpOnly:  ck.HttpOnly,
		}
		t.records[pc.key()] = trackedCookieEvent{Cookie: pc, Deleted: deleted}
	}
}

func (t *ssoCookieTracker) snapshot() []trackedCookieEvent {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]trackedCookieEvent, 0, len(t.records))
	for _, ev := range t.records {
		out = append(out, ev)
	}
	return out
}

func formatCookieSummary(cookies []PersistedCookie) string {
	if len(cookies) == 0 {
		return "none"
	}
	parts := make([]string, 0, len(cookies))
	for _, pc := range cookies {
		meta := "session"
		if pc.ExpiresAt != "" {
			meta = "exp=" + pc.ExpiresAt
		}
		if pc.HttpOnly {
			meta += ",HttpOnly"
		}
		if pc.Secure {
			meta += ",Secure"
		}
		parts = append(parts, fmt.Sprintf("%s%s %s(%s)", pc.Host, normalizeCookiePath(pc.Path), pc.Name, meta))
	}
	return strings.Join(parts, " | ")
}

var ssoProbeURLs = []string{
	"https://uia.njfu.edu.cn/",
	"https://uia.njfu.edu.cn/authserver/",
	"https://uia.njfu.edu.cn/authserver/login",
	"https://idp-lib.njfu.edu.cn/",
	"https://idp-lib.njfu.edu.cn/idp/",
	"https://idp-lib.njfu.edu.cn/idp/profile/SAML2/POST/SSO",
}

func loadPersistedSSOCookies(cfg Config, now time.Time) (active []PersistedCookie, expired []PersistedCookie) {
	seen := make(map[string]bool)
	appendCookie := func(pc PersistedCookie) {
		if !isTrackedSSOHost(pc.Host) || pc.Name == "" || pc.Value == "" {
			return
		}
		pc.Host = strings.ToLower(pc.Host)
		pc.Path = normalizeCookiePath(pc.Path)
		if pc.isExpired(now) {
			expired = append(expired, pc)
			return
		}
		k := pc.key()
		if !seen[k] {
			seen[k] = true
			active = append(active, pc)
		}
	}
	switch raw := cfg["sso_cookies"].(type) {
	case []PersistedCookie:
		for _, pc := range raw {
			appendCookie(pc)
		}
	case []interface{}:
		for _, item := range raw {
			m, ok := item.(map[string]interface{})
			if !ok {
				continue
			}
			host, _ := m["host"].(string)
			name, _ := m["name"].(string)
			val, _ := m["value"].(string)
			domain, _ := m["domain"].(string)
			path, _ := m["path"].(string)
			exp, _ := m["expires_at"].(string)
			sec, _ := m["secure"].(bool)
			httpOnly, _ := m["http_only"].(bool)
			appendCookie(PersistedCookie{
				Host:      host,
				Name:      name,
				Value:     val,
				Domain:    domain,
				Path:      path,
				ExpiresAt: exp,
				Secure:    sec,
				HttpOnly:  httpOnly,
			})
		}
	}
	// Backward compatibility: migrate legacy flat uia_cookies map for names not
	// already stored in sso_cookies.
	existingUIAName := make(map[string]bool)
	for _, pc := range active {
		if strings.EqualFold(pc.Host, "uia.njfu.edu.cn") {
			existingUIAName[pc.Name] = true
		}
	}
	for name, rawVal := range getMap(cfg, "uia_cookies") {
		val, ok := rawVal.(string)
		if !ok || name == "" || val == "" || existingUIAName[name] {
			continue
		}
		pc := PersistedCookie{
			Host:  "uia.njfu.edu.cn",
			Name:  name,
			Value: val,
			Path:  "/",
		}
		k := pc.key()
		if !seen[k] {
			seen[k] = true
			active = append(active, pc)
		}
	}
	return active, expired
}

func sortPersistedCookies(list []PersistedCookie) {
	// Insertion sort keeps imports minimal (no extra sort import required).
	for i := 1; i < len(list); i++ {
		cur := list[i]
		j := i - 1
		for j >= 0 && list[j].key() > cur.key() {
			list[j+1] = list[j]
			j--
		}
		list[j+1] = cur
	}
}

func mergeSSOCookies(existing []PersistedCookie, events []trackedCookieEvent, jarProbed []PersistedCookie, now time.Time) (persisted []PersistedCookie, memSnap []PersistedCookie, deleted []string) {
	merged := make(map[string]PersistedCookie, len(existing)+len(events)+len(jarProbed))
	byHostName := make(map[string]string)

	for _, pc := range existing {
		if pc.isExpired(now) || pc.Name == "" || pc.Value == "" {
			continue
		}
		pc.Host = strings.ToLower(pc.Host)
		pc.Path = normalizeCookiePath(pc.Path)
		k := pc.key()
		merged[k] = pc
		byHostName[pc.Host+"|"+pc.Name] = k
	}

	memMerged := make(map[string]PersistedCookie, len(merged))
	for k, pc := range merged {
		memMerged[k] = pc
	}

	for _, ev := range events {
		pc := ev.Cookie
		pc.Host = strings.ToLower(pc.Host)
		pc.Path = normalizeCookiePath(pc.Path)
		k := pc.key()
		if ev.Deleted || pc.isExpired(now) {
			for mk, cur := range merged {
				if cur.Host == pc.Host && cur.Name == pc.Name && sameCookiePathIgnoreTrailingSlash(cur.Path, pc.Path) {
					deleted = append(deleted, fmt.Sprintf("%s%s %s", cur.Host, cur.Path, cur.Name))
					delete(merged, mk)
					delete(memMerged, mk)
					if byHostName[pc.Host+"|"+pc.Name] == mk {
						delete(byHostName, pc.Host+"|"+pc.Name)
					}
				}
			}
			delete(memMerged, k)
			continue
		}
		// Remove any stale trailing-slash twin (e.g. /authserver vs /authserver/)
		// so updating a cookie never leaves duplicate old+new entries behind.
		for mk, cur := range merged {
			if mk != k && cur.Host == pc.Host && cur.Name == pc.Name && sameCookiePathIgnoreTrailingSlash(cur.Path, pc.Path) {
				delete(merged, mk)
				delete(memMerged, mk)
			}
		}
		memMerged[k] = pc
		if !isTransientSessionCookie(pc.Name, pc.ExpiresAt) {
			merged[k] = pc
			byHostName[pc.Host+"|"+pc.Name] = k
		}
	}

	for _, pc := range jarProbed {
		if pc.Name == "" || pc.Value == "" {
			continue
		}
		pc.Host = strings.ToLower(pc.Host)
		pc.Path = normalizeCookiePath(pc.Path)
		// If we already know richer metadata for this (host, name) with the same value,
		// keep the existing entry (don't duplicate under a deeper probe URL path).
		if existingKey, ok := byHostName[pc.Host+"|"+pc.Name]; ok {
			if cur, exists := memMerged[existingKey]; exists && cur.Value == pc.Value {
				continue
			}
		}
		k := pc.key()
		if _, exists := memMerged[k]; !exists {
			memMerged[k] = pc
		}
		if !isTransientSessionCookie(pc.Name, pc.ExpiresAt) {
			if _, exists := merged[k]; !exists {
				merged[k] = pc
				byHostName[pc.Host+"|"+pc.Name] = k
			}
		}
	}

	persisted = make([]PersistedCookie, 0, len(merged))
	for _, pc := range merged {
		persisted = append(persisted, pc)
	}
	sortPersistedCookies(persisted)

	memSnap = make([]PersistedCookie, 0, len(memMerged))
	for _, pc := range memMerged {
		memSnap = append(memSnap, pc)
	}
	sortPersistedCookies(memSnap)
	return persisted, memSnap, deleted
}

func captureSSOCookies(jar http.CookieJar) {
	captureSSOCookiesWithTracker(jar, nil)
}

func captureSSOCookiesWithTracker(jar http.CookieJar, tracker *ssoCookieTracker) {
	if jar == nil {
		return
	}
	now := time.Now().UTC()
	var events []trackedCookieEvent
	if tracker != nil {
		events = tracker.snapshot()
	}

	var probed []PersistedCookie
	seenHostNameVal := make(map[string]bool)
	for _, rawURL := range ssoProbeURLs {
		u, err := url.Parse(rawURL)
		if err != nil {
			continue
		}
		host := strings.ToLower(u.Hostname())
		probePath := normalizeCookiePath(u.Path)
		for _, ck := range jar.Cookies(u) {
			if ck.Name == "" || ck.Value == "" {
				continue
			}
			// Shorter probe URLs come first, so skip duplicates with the same value
			// that merely showed up again on deeper paths.
			dedup := host + "|" + ck.Name + "|" + ck.Value
			if seenHostNameVal[dedup] {
				continue
			}
			seenHostNameVal[dedup] = true
			probed = append(probed, PersistedCookie{
				Host:  host,
				Name:  ck.Name,
				Value: ck.Value,
				Path:  probePath,
			})
		}
	}

	var persisted, memSnap []PersistedCookie
	var deleted []string
	var expired []PersistedCookie
	shouldSave := false

	saveErr := UpdateConfig(func(cfg Config) error {
		var existing []PersistedCookie
		existing, expired = loadPersistedSSOCookies(cfg, now)
		if len(expired) > 0 {
			log.Printf("[SSO Cookie] 已清理过期的本地 Cookie: %s\n", formatCookieSummary(expired))
		}
		persisted, memSnap, deleted = mergeSSOCookies(existing, events, probed, now)
		if len(deleted) > 0 {
			log.Printf("[SSO Cookie] 服务端已清除/过期 Cookie: %s\n", strings.Join(deleted, " | "))
		}
		if len(persisted) == 0 && len(deleted) == 0 && len(expired) == 0 {
			return errNoConfigWrite
		}
		shouldSave = true
		cfg["sso_cookies"] = persisted
		legacyUIA := make(map[string]string)
		for _, pc := range persisted {
			if strings.EqualFold(pc.Host, "uia.njfu.edu.cn") && !isTransientSessionCookie(pc.Name, pc.ExpiresAt) {
				legacyUIA[pc.Name] = pc.Value
			}
		}
		if len(legacyUIA) > 0 {
			cfg["uia_cookies"] = legacyUIA
		} else {
			delete(cfg, "uia_cookies")
		}
		return nil
	})

	if len(memSnap) > 0 {
		sharedSSOMu.Lock()
		sharedSSOCookies = memSnap
		sharedSSOAt = time.Now()
		sharedSSOMu.Unlock()
	}

	if shouldSave {
		if saveErr != nil {
			log.Printf("[SSO Cookie] 持久化失败: %v\n", saveErr)
		} else {
			log.Printf("[SSO Cookie] 已捕获并持久化 %d 个 Cookie: %s\n", len(persisted), formatCookieSummary(persisted))
		}
	}
}

func injectSharedSSOCookies(jar http.CookieJar) {
	if jar == nil {
		return
	}
	now := time.Now().UTC()
	cfg := LoadConfig()
	persisted, expired := loadPersistedSSOCookies(cfg, now)
	if len(expired) > 0 {
		log.Printf("[SSO Cookie] 跳过已过期的持久化 Cookie: %s\n", formatCookieSummary(expired))
	}

	toInject := make(map[string]PersistedCookie, len(persisted))
	for _, pc := range persisted {
		toInject[pc.key()] = pc
	}

	sharedSSOMu.Lock()
	if len(sharedSSOCookies) > 0 && time.Since(sharedSSOAt) <= 2*time.Hour {
		for _, pc := range sharedSSOCookies {
			if pc.isExpired(now) {
				continue
			}
			toInject[pc.key()] = pc
		}
	}
	sharedSSOMu.Unlock()

	if len(toInject) == 0 {
		return
	}

	list := make([]PersistedCookie, 0, len(toInject))
	for _, pc := range toInject {
		list = append(list, pc)
	}
	sortPersistedCookies(list)

	for _, pc := range list {
		target := "https://" + pc.Host + normalizeCookiePath(pc.Path)
		u, err := url.Parse(target)
		if err != nil {
			continue
		}
		jar.SetCookies(u, []*http.Cookie{pc.toHTTPCookie()})
	}
	log.Printf("[SSO Cookie] 已恢复 %d 个会话 Cookie: %s\n", len(list), formatCookieSummary(list))
}

func clearSharedSSOCookies() {
	sharedSSOMu.Lock()
	sharedSSOCookies = nil
	sharedSSOAt = time.Time{}
	sharedSSOMu.Unlock()
}

// isCasDeviceTrustPage detects the 2026 NJFU CAS "new device detected" prompt
// (casTrustDeviceView.jsp / deviceTrust.js) whose WebFlow events are
// trustDevice (remember) and trustOnce (sign in once).
func isCasDeviceTrustPage(pageURL, body string, doc *goquery.Document) bool {
	u, err := url.Parse(pageURL)
	if err != nil || !strings.EqualFold(u.Hostname(), "uia.njfu.edu.cn") {
		return false
	}
	// Ignore initial login page that merely loads deviceTrust.js as a static script.
	if findCasLoginForm(doc) != nil {
		return false
	}
	if strings.Contains(body, "检测到新的登录设备") ||
		strings.Contains(body, "New sign-in device detected") ||
		strings.Contains(body, "设为可信任设备") ||
		strings.Contains(body, "casTrustDeviceView") ||
		strings.Contains(body, "openDeviceTrustModal") {
		return true
	}
	if doc != nil {
		matched := false
		doc.Find("input[name='_eventId'], button[name='_eventId']").EachWithBreak(func(_ int, s *goquery.Selection) bool {
			v := selValue(s, "value")
			if v == "trustDevice" || v == "trustOnce" {
				matched = true
				return false
			}
			return true
		})
		return matched
	}
	return false
}

// buildDeviceTrustPending builds a pending challenge for the CAS device trust prompt.
func buildDeviceTrustPending(client *WosLoginClient, pageURL string, doc *goquery.Document) *PendingAuthSession {
	action := pageURL
	execVal := ""
	fields := url.Values{}
	if doc != nil {
		var form *goquery.Selection
		doc.Find("form").EachWithBreak(func(_ int, s *goquery.Selection) bool {
			if s.Find("input[name='execution']").Length() > 0 {
				form = s
				return false
			}
			return true
		})
		if form != nil {
			action = resolveAction(pageURL, selValue(form, "action"))
			fields = casFields(form)
			execVal = strings.TrimSpace(fields.Get("execution"))
		}
	}
	return &PendingAuthSession{
		ID:         fmt.Sprintf("auth-%d", time.Now().UnixNano()),
		Service:    client.service,
		Client:     client,
		Kind:       ChallengeDeviceTrust,
		PageURL:    pageURL,
		FormAction: action,
		Execution:  execVal,
		Fields:     fields,
		Message:    "检测到新的登录设备，请选择「设为可信任设备」或「仅登录一次」以继续登录",
		CreatedAt:  time.Now(),
	}
}

// isAllowedCASFormAction ensures CAS credential / 2FA / captcha / device-trust
// POSTs stay on https://uia.njfu.edu.cn (or the same loopback host in unit tests).
func isAllowedCASFormAction(pageURL, actionURL string) bool {
	u, err := url.Parse(strings.TrimSpace(actionURL))
	if err != nil || u.Hostname() == "" || u.User != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if u.Scheme == "https" && host == "uia.njfu.edu.cn" {
		return true
	}
	if pageURL != "" {
		if pu, err2 := url.Parse(pageURL); err2 == nil &&
			(u.Scheme == "http" || u.Scheme == "https") &&
			strings.EqualFold(pu.Hostname(), host) &&
			(host == "127.0.0.1" || host == "localhost" || host == "::1") {
			return true
		}
	}
	return false
}

// submitDeviceTrustChoice submits either trustDevice or trustOnce to CAS WebFlow.
func submitDeviceTrustChoice(p *PendingAuthSession, trust bool) (*http.Response, string, *goquery.Document, error) {
	if p == nil || p.Client == nil {
		return nil, "", nil, errors.New("当前没有待处理的设备信任会话")
	}
	data := url.Values{}
	for k, vals := range p.Fields {
		for _, v := range vals {
			data.Add(k, v)
		}
	}
	eventID := "trustOnce"
	if trust {
		eventID = "trustDevice"
	}
	if p.Execution != "" {
		data.Set("execution", p.Execution)
	}
	data.Set("_eventId", eventID)

	action := p.FormAction
	if action == "" {
		action = p.PageURL
	}
	if !isAllowedCASFormAction(p.PageURL, action) {
		return nil, "", nil, errors.New("refusing to submit device trust choice to untrusted host")
	}
	log.Printf("[CAS DeviceTrust] 提交设备信任选择: event=%s action=%s\n", eventID, redactURLForLog(action))
	req, err := http.NewRequest("POST", action, strings.NewReader(data.Encode()))
	if err != nil {
		return nil, "", nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://uia.njfu.edu.cn")
	req.Header.Set("Referer", p.PageURL)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")

	resp, body, doc, err := p.Client.doReq(req)
	if err != nil {
		return nil, "", nil, err
	}
	return p.Client.completeSSOFrom(resp, body, doc, true)
}

// findCasDynamicCodeForm detects the NJFU CAS SMS/WeChat/CPDaily/OTP secondary
// authentication page before generic form auto-submission can misfire.
func findCasDynamicCodeForm(doc *goquery.Document) (*goquery.Selection, string) {
	if doc == nil {
		return nil, ""
	}
	if form := doc.Find("form#casDynamicLoginForm"); form.Length() > 0 {
		field := "dynamicCode"
		if form.Find("input[name='smsCode']").Length() > 0 && form.Find("input[name='dynamicCode']").Length() == 0 {
			field = "smsCode"
		} else if form.Find("input[name='smscode']").Length() > 0 && form.Find("input[name='dynamicCode']").Length() == 0 {
			field = "smscode"
		}
		return form.First(), field
	}
	// Do not misclassify secondary tabs (fm2/fmotp) on the main login page.
	if findCasLoginForm(doc) != nil {
		return nil, ""
	}
	var found *goquery.Selection
	var fieldName string
	doc.Find("form").EachWithBreak(func(_ int, s *goquery.Selection) bool {
		// Check NJFU CAS double-factor form (_eventId=doubleSubmit or camelCase smsCode).
		for _, candidate := range []string{"smsCode", "dynamicCode", "smscode", "otpCode"} {
			if s.Find(fmt.Sprintf("input[name='%s']", candidate)).Length() > 0 {
				found = s
				fieldName = candidate
				return false
			}
		}
		if s.Find("input[name='_eventId'][value='doubleSubmit']").Length() > 0 {
			found = s
			fieldName = "smsCode"
			return false
		}
		return true
	})
	return found, fieldName
}

var ajaxSendURLRe = regexp.MustCompile(`(?i)(?:contextPath\s*\+\s*["']|["'])((?:/authserver)?/[^"'\s]*(?:sendSms_double|sendSms|sendDouble|doubleAuth|sendCode|getDynamicCode|sendMsg)[^"'\s]*)["']`)

// extractDoubleAuthSendURL inspects inline scripts on the CAS doubleSubmit page
// to locate the exact SMS dispatch endpoint used by this CAS deployment.
// Never pick /smsLogin/sendSms (the SMS-login tab endpoint) for double-factor 2FA.
func extractDoubleAuthSendURL(pageURL string, doc *goquery.Document) string {
	if doc == nil {
		return ""
	}
	var fallback string
	var chosen string
	doc.Find("script:not([src])").EachWithBreak(func(_ int, s *goquery.Selection) bool {
		matches := ajaxSendURLRe.FindAllStringSubmatch(s.Text(), -1)
		for _, m := range matches {
			path := strings.TrimSpace(m[1])
			if path == "" || strings.Contains(path, ".js") || strings.Contains(path, ".css") {
				continue
			}
			if strings.HasPrefix(path, "/") && !strings.HasPrefix(path, "/authserver/") {
				path = "/authserver" + path
			}
			full := resolveAction(pageURL, path)
			if !isAllowedCASFormAction(pageURL, full) {
				continue
			}
			lower := strings.ToLower(path)
			if strings.Contains(lower, "sendsms_double") || strings.Contains(lower, "senddouble") || strings.Contains(lower, "doubleauth") {
				chosen = full
				return false
			}
			if !strings.HasSuffix(lower, "/sendsms") && fallback == "" {
				fallback = full
			}
		}
		return true
	})
	if chosen != "" {
		return chosen
	}
	return fallback
}

func isCasDynamicCodePage(pageURL string, doc *goquery.Document) bool {
	u, err := url.Parse(pageURL)
	if err != nil || !strings.EqualFold(u.Hostname(), "uia.njfu.edu.cn") {
		return false
	}
	if form, _ := findCasDynamicCodeForm(doc); form != nil {
		return true
	}
	if doc != nil && findCasLoginForm(doc) == nil {
		htmlStr, _ := doc.Html()
		if strings.Contains(htmlStr, "doubleExecutionKey") ||
			strings.Contains(htmlStr, "login_double.js") ||
			(strings.Contains(htmlStr, "二次认证") && strings.Contains(htmlStr, "sendSms_double")) {
			return true
		}
	}
	return false
}

// describeCASPageForLog produces a redacted diagnostic summary of an unexpected
// CAS page (never prints passwords, cookies, or full JWT execution tokens).
func describeCASPageForLog(pageURL string, doc *goquery.Document) string {
	if doc == nil {
		return "empty document"
	}
	title := strings.TrimSpace(doc.Find("title").First().Text())
	var parts []string
	if title != "" {
		parts = append(parts, "title="+title)
	}
	if errMsg := casLoginErrorMessage(doc); errMsg != "" {
		parts = append(parts, "msg="+errMsg)
	}
	doc.Find("form").Each(func(i int, f *goquery.Selection) {
		if i >= 4 {
			return
		}
		fid := selValue(f, "id")
		action := selValue(f, "action")
		if idx := strings.Index(action, "?"); idx > 0 {
			action = action[:idx]
		}
		var inputs []string
		f.Find("input, button").Each(func(_ int, el *goquery.Selection) {
			name := selValue(el, "name")
			typ := selValue(el, "type")
			if name == "" && typ == "" {
				return
			}
			desc := name
			if typ != "" {
				desc += ":" + typ
			}
			if name == "_eventId" {
				if v := selValue(el, "value"); v != "" {
					desc += "=" + v
				}
			}
			inputs = append(inputs, desc)
		})
		parts = append(parts, fmt.Sprintf("form[%s action=%s inputs=%v]", fid, action, inputs))
	})
	snippet := strings.Join(strings.Fields(doc.Find("body").Text()), " ")
	runes := []rune(snippet)
	if len(runes) > 160 {
		snippet = string(runes[:160]) + "..."
	}
	if snippet != "" {
		parts = append(parts, "text="+snippet)
	}
	return strings.Join(parts, " | ")
}

// hasVisibleCaptchaInput checks whether the CAS login form visibly asks for an
// image captcha code (skipping hidden placeholder inputs inside display:none nodes).
func hasVisibleCaptchaInput(form *goquery.Selection) bool {
	if form == nil {
		return false
	}
	found := false
	form.Find("input[name='captchaResponse'], input[name='captcha'], input#captchaResponse").EachWithBreak(func(_ int, s *goquery.Selection) bool {
		typ := strings.ToLower(selValue(s, "type"))
		if typ == "hidden" {
			return true
		}
		hidden := false
		for cur := s; cur.Length() > 0; cur = cur.Parent() {
			style := strings.ToLower(strings.ReplaceAll(selValue(cur, "style"), " ", ""))
			if strings.Contains(style, "display:none") || strings.Contains(style, "visibility:hidden") {
				hidden = true
				break
			}
			if goquery.NodeName(cur) == "form" {
				break
			}
		}
		if !hidden {
			found = true
			return false
		}
		return true
	})
	return found
}

// extractDynamicHint pulls any helpful hint text (like masked mobile info) from
// the dynamic code verification page.
func extractDynamicHint(doc *goquery.Document, form *goquery.Selection) string {
	for _, sel := range []string{"#dynamicCodeTip", ".dynamic-tip", "#mobile", "#sendTip", ".auth-tip", "p.tip"} {
		if txt := strings.TrimSpace(doc.Find(sel).First().Text()); txt != "" && len([]rune(txt)) <= 120 {
			return txt
		}
	}
	if form != nil {
		if txt := strings.TrimSpace(form.Find("span.help-block, div.tip").First().Text()); txt != "" && len([]rune(txt)) <= 120 {
			return txt
		}
	}
	return ""
}

// checkNeedCaptcha queries CAS authserver/needCaptcha.html within the same session.
func (c *WosLoginClient) checkNeedCaptcha(pageURL, username string) bool {
	u, err := url.Parse(pageURL)
	if err != nil || !strings.EqualFold(u.Hostname(), "uia.njfu.edu.cn") {
		return false
	}
	target := fmt.Sprintf("https://uia.njfu.edu.cn/authserver/needCaptcha.html?username=%s&_=%d",
		url.QueryEscape(strings.TrimSpace(username)), time.Now().UnixMilli())
	req, err := http.NewRequest("GET", target, nil)
	if err != nil {
		return false
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	req.Header.Set("Referer", pageURL)
	resp, err := c.client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(string(raw)), "true")
}

// fetchCaptchaImage downloads authserver/captcha.html in the same session and
// returns a data URI suitable for direct rendering inside the native desktop client.
func (c *WosLoginClient) fetchCaptchaImage(pageURL string) (string, error) {
	referer := pageURL
	if referer == "" {
		referer = "https://uia.njfu.edu.cn/authserver/login"
	}
	target := fmt.Sprintf("https://uia.njfu.edu.cn/authserver/captcha.html?ts=%d", time.Now().UnixMilli())
	req, err := http.NewRequest("GET", target, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "image/avif,image/webp,image/png,image/jpeg,*/*;q=0.8")
	req.Header.Set("Referer", referer)
	resp, err := c.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("captcha HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return "", err
	}
	if len(raw) == 0 {
		return "", errors.New("empty captcha image")
	}
	ct := resp.Header.Get("Content-Type")
	if ct == "" || !strings.HasPrefix(strings.ToLower(ct), "image/") {
		ct = http.DetectContentType(raw)
	}
	if i := strings.Index(ct, ";"); i > 0 {
		ct = strings.TrimSpace(ct[:i])
	}
	return "data:" + ct + ";base64," + base64.StdEncoding.EncodeToString(raw), nil
}

// sendDynamicCodeOnPending calls the appropriate NJFU CAS SMS/dynamic-code
// dispatch endpoint using the live pending HTTP session:
//   - Modern doubleSubmit / smsCode 2FA: POST /authserver/smsLogin/sendSms_double
//     with request_username=<studentID> and type=<form type, default "1">
//   - Legacy casDynamicLoginForm: POST /authserver/getDynamicCode.do
//     with userName=<studentID> and authCodeTypeName=reAuthDynamicCodeType
func sendDynamicCodeOnPending(p *PendingAuthSession, phoneOverride string) (ok bool, msg string, mobile string, err error) {
	if p == nil || p.Client == nil {
		return false, "", "", errors.New("当前没有待处理的二次验证会话")
	}

	username := strings.TrimSpace(p.Client.username)
	p.mu.Lock()
	if phone := strings.TrimSpace(phoneOverride); phone != "" && p.Phone == "" {
		p.Phone = phone
	}
	displayPhone := strings.TrimSpace(p.Phone)

	doubleType := strings.TrimSpace(p.DoubleType)
	if doubleType == "" {
		doubleType = strings.TrimSpace(p.Fields.Get("type"))
	}
	if doubleType == "" {
		doubleType = "1"
	}
	eventID := p.EventID
	codeField := p.CodeField
	sendURL := p.SendURL
	pageURL := p.PageURL
	p.mu.Unlock()

	isDoubleFactor := eventID == "doubleSubmit" || codeField == "smsCode" || codeField == "smscode" ||
		strings.Contains(strings.ToLower(sendURL), "sendsms_double")

	type candidate struct {
		endpoint string
		data     url.Values
		mode     string // "sendSms_double" or "dynamic"
		referer  string
	}
	var cands []candidate

	if isDoubleFactor {
		endpoint := "https://uia.njfu.edu.cn/authserver/smsLogin/sendSms_double"
		if strings.Contains(strings.ToLower(sendURL), "sendsms_double") ||
			strings.Contains(strings.ToLower(sendURL), "senddouble") ||
			strings.Contains(strings.ToLower(sendURL), "doubleauth") {
			endpoint = sendURL
		}
		d := url.Values{}
		d.Set("request_username", username)
		d.Set("type", doubleType)
		ref := pageURL
		if ref == "" {
			ref = "https://uia.njfu.edu.cn/authserver/login"
		}
		cands = append(cands, candidate{endpoint: endpoint, data: d, mode: "sendSms_double", referer: ref})
	}

	dyn := url.Values{}
	dyn.Set("userName", username)
	dyn.Set("authCodeTypeName", "reAuthDynamicCodeType")
	cands = append(cands, candidate{
		endpoint: "https://uia.njfu.edu.cn/authserver/getDynamicCode.do",
		data:     dyn,
		mode:     "dynamic",
		referer:  pageURL,
	})

	var lastErrMsg string
	seen := map[string]bool{}
	for _, cand := range cands {
		if seen[cand.endpoint] {
			continue
		}
		seen[cand.endpoint] = true

		log.Printf("[CAS 2FA] 请求发送验证码: url=%s mode=%s type=%s\n", cand.endpoint, cand.mode, doubleType)
		req, reqErr := http.NewRequest("POST", cand.endpoint, strings.NewReader(cand.data.Encode()))
		if reqErr != nil {
			continue
		}
		req.Header.Set("User-Agent", userAgent)
		req.Header.Set("X-Requested-With", "XMLHttpRequest")
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=UTF-8")
		req.Header.Set("Origin", "https://uia.njfu.edu.cn")
		if cand.referer != "" {
			req.Header.Set("Referer", cand.referer)
		}
		req.Header.Set("Accept", "application/json, text/javascript, */*; q=0.01")

		resp, doErr := p.Client.client.Do(req)
		if doErr != nil {
			lastErrMsg = doErr.Error()
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()

		bodyTrim := strings.TrimSpace(string(body))
		log.Printf("[CAS 2FA] 发送接口响应: url=%s http=%d body=%s\n", cand.endpoint, resp.StatusCode, truncateRunes(bodyTrim, 220))
		if resp.StatusCode != http.StatusOK {
			lastErrMsg = fmt.Sprintf("HTTP %d", resp.StatusCode)
			continue
		}

		// Handle modern /smsLogin/sendSms_double JSON: {success, errormsg, message, mobile}
		var rawMap map[string]any
		if err := json.Unmarshal(body, &rawMap); err == nil {
			if succ, hasSucc := rawMap["success"].(bool); hasSucc {
				m, _ := rawMap["mobile"].(string)
				if m == "" {
					m = displayPhone
				}
				if succ {
					hint := "短信验证码已发送，请在 2 分钟内输入"
					if msgStr, _ := rawMap["msg"].(string); msgStr != "" {
						hint = msgStr
					} else if msgStr, _ := rawMap["message"].(string); msgStr != "" {
						hint = msgStr
					}
					if m != "" {
						hint = fmt.Sprintf("%s（%s）", hint, m)
					}
					p.mu.Lock()
					p.DynamicSent = true
					p.DynamicHint = hint
					p.Message = hint
					p.mu.Unlock()
					return true, hint, m, nil
				}
				errText, _ := rawMap["errormsg"].(string)
				if errText == "" {
					errText, _ = rawMap["message"].(string)
				}
				if errText == "" {
					errText, _ = rawMap["msg"].(string)
				}
				if errText == "" {
					errText = "验证码发送失败"
				}
				return false, errText, m, nil
			}
			// Handle legacy getDynamicCode.do JSON: {res, returnMessage, mobile}
			if resStr, _ := rawMap["res"].(string); resStr != "" {
				retMsg, _ := rawMap["returnMessage"].(string)
				m, _ := rawMap["mobile"].(string)
				if m == "" {
					m = displayPhone
				}
				if resStr == "success" || resStr == "wechat_success" || resStr == "cpdaily_success" {
					hint := retMsg
					if hint == "" {
						hint = "动态码已发送"
					}
					if m != "" {
						hint = fmt.Sprintf("%s（%s）", hint, m)
					}
					p.mu.Lock()
					p.DynamicSent = true
					p.DynamicHint = hint
					p.Message = hint
					p.mu.Unlock()
					return true, retMsg, m, nil
				}
				if retMsg == "" {
					retMsg = "动态码发送失败（" + resStr + "）"
				}
				lastErrMsg = retMsg
				continue
			}
			// Handle generic {code: 0 / 200, message/msg}
			if codeVal, hasCode := rawMap["code"].(float64); hasCode && (codeVal == 0 || codeVal == 200) {
				msgStr, _ := rawMap["msg"].(string)
				if msgStr == "" {
					msgStr, _ = rawMap["message"].(string)
				}
				if msgStr == "" {
					msgStr = "验证码已发送"
				}
				p.mu.Lock()
				p.DynamicSent = true
				p.DynamicHint = msgStr
				p.Message = msgStr
				p.mu.Unlock()
				return true, msgStr, displayPhone, nil
			}
		}
		lastErrMsg = bodyTrim
	}
	if lastErrMsg == "" {
		lastErrMsg = "未找到可用的验证码发送接口"
	}
	return false, lastErrMsg, displayPhone, nil
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "..."
}

// buildDynamicPending constructs the pending challenge state from a CAS dynamic code / doubleSubmit page.
func buildDynamicPending(client *WosLoginClient, pageURL string, doc *goquery.Document) *PendingAuthSession {
	form, codeField := findCasDynamicCodeForm(doc)
	if codeField == "" {
		codeField = "dynamicCode"
	}
	action := pageURL
	execVal := "e1s2"
	eventID := "submit"
	phoneVal := ""
	doubleType := "1"
	fields := url.Values{}
	if form != nil {
		action = resolveAction(pageURL, selValue(form, "action"))
		fields = casFields(form)
		if v := strings.TrimSpace(fields.Get("execution")); v != "" {
			execVal = v
		}
		if v := strings.TrimSpace(fields.Get("_eventId")); v != "" {
			eventID = v
		}
		phoneVal = strings.TrimSpace(fields.Get("phone"))
		if v := strings.TrimSpace(fields.Get("type")); v != "" {
			doubleType = v
		}
	}
	if doc != nil {
		if phoneVal == "" {
			if sel := doc.Find("input[name='phone'], input#phone").First(); sel.Length() > 0 {
				phoneVal = strings.TrimSpace(selValue(sel, "value"))
			}
		}
		if sel := doc.Find("input[name='type'], input#type").First(); sel.Length() > 0 {
			if v := strings.TrimSpace(selValue(sel, "value")); v != "" {
				doubleType = v
			}
		}
		if sel := doc.Find("input[name='execution']").First(); sel.Length() > 0 {
			if v := strings.TrimSpace(selValue(sel, "value")); v != "" && execVal == "e1s2" {
				execVal = v
			}
		}
	}
	sendURL := extractDoubleAuthSendURL(pageURL, doc)
	if sendURL == "" && (eventID == "doubleSubmit" || codeField == "smsCode" || codeField == "smscode") {
		sendURL = "https://uia.njfu.edu.cn/authserver/smsLogin/sendSms_double"
	}
	if sendURL != "" {
		log.Printf("[CAS 2FA] 短信发送端点: %s (type=%s)\n", sendURL, doubleType)
	}
	hint := extractDynamicHint(doc, form)
	msg := "统一认证触发双因素二次验证，请先点击「发送动态码」并输入收到的短信验证码"
	if eventID == "doubleSubmit" && phoneVal != "" {
		msg = fmt.Sprintf("统一认证需要双因素短信验证（绑定手机号：%s），请点击「发送动态码」", phoneVal)
	} else if codeField == "otpCode" {
		msg = "统一认证触发一次性口令（OTP）验证，请输入动态口令"
	}
	if errMsg := casLoginErrorMessage(doc); errMsg != "" {
		msg = errMsg
	} else if hint != "" {
		msg = hint
	}
	return &PendingAuthSession{
		ID:          fmt.Sprintf("auth-%d", time.Now().UnixNano()),
		Service:     client.service,
		Client:      client,
		Kind:        ChallengeDynamic,
		PageURL:     pageURL,
		FormAction:  action,
		Execution:   execVal,
		CodeField:   codeField,
		EventID:     eventID,
		Phone:       phoneVal,
		DoubleType:  doubleType,
		SendURL:     sendURL,
		Fields:      fields,
		DynamicHint: hint,
		Message:     msg,
		CreatedAt:   time.Now(),
	}
}

// buildCaptchaPending downloads a fresh captcha image and builds a pending challenge state.
func buildCaptchaPending(client *WosLoginClient, pageURL, body string, doc *goquery.Document, msg string) (*PendingAuthSession, error) {
	form := findCasLoginForm(doc)
	action := pageURL
	fields := url.Values{}
	if form != nil {
		action = resolveAction(pageURL, selValue(form, "action"))
		fields = casFields(form)
	}
	salt := extractCasSalt(form, body)
	imgURI, err := client.fetchCaptchaImage(pageURL)
	if err != nil {
		return nil, fmt.Errorf("获取图形验证码失败: %w", err)
	}
	if msg == "" {
		msg = "统一认证需要输入图形验证码"
	}
	return &PendingAuthSession{
		ID:           fmt.Sprintf("auth-%d", time.Now().UnixNano()),
		Service:      client.service,
		Client:       client,
		Kind:         ChallengeCaptcha,
		PageURL:      pageURL,
		FormAction:   action,
		Execution:    fields.Get("execution"),
		Salt:         salt,
		Fields:       fields,
		Message:      msg,
		CaptchaImage: imgURI,
		CreatedAt:    time.Now(),
	}, nil
}

// extractJSRedirect finds safe HTTP(S) JS or meta-refresh redirects used by the
// updated CAS/authcenter callback pages.
func extractJSRedirect(pageURL string, doc *goquery.Document) string {
	if doc == nil {
		return ""
	}
	candidates := []string{}
	doc.Find("script:not([src])").Each(func(_ int, s *goquery.Selection) {
		text := s.Text()
		if matches := jsRedirectRe.FindAllStringSubmatch(text, -1); len(matches) > 0 {
			for _, m := range matches {
				if m[1] != "" {
					candidates = append(candidates, m[1])
				} else if m[2] != "" {
					candidates = append(candidates, m[2])
				}
			}
		}
	})
	doc.Find("meta[http-equiv]").Each(func(_ int, s *goquery.Selection) {
		if strings.EqualFold(selValue(s, "http-equiv"), "refresh") {
			if m := metaRefreshRe.FindStringSubmatch(selValue(s, "content")); len(m) > 1 {
				candidates = append(candidates, m[1])
			}
		}
	})
	for _, raw := range candidates {
		raw = strings.TrimSpace(strings.ReplaceAll(raw, "&amp;", "&"))
		if raw == "" || strings.HasPrefix(strings.ToLower(raw), "javascript:") {
			continue
		}
		target := resolveAction(pageURL, raw)
		u, err := url.Parse(target)
		if err != nil || u.Scheme != "https" || u.User != nil {
			continue
		}
		if !hostAllowedForRedirect(u.Hostname()) {
			continue
		}
		if target == pageURL {
			continue
		}
		return target
	}
	return ""
}

func hostAllowedForRedirect(host string) bool {
	h := strings.ToLower(host)
	return ssoFormHosts[h] || h == "ds.carsi.edu.cn" || h == "kns.cnki.net"
}

// extractCasSalt extracts the AES encryption salt if present on the CAS page.
func extractCasSalt(form *goquery.Selection, body string) string {
	if form != nil {
		for _, id := range []string{"pwdDefaultEncryptSalt", "dynamicPwdEncryptSalt"} {
			if sel := form.Find(fmt.Sprintf("input#%s", id)); sel.Length() > 0 {
				if v := strings.TrimSpace(selValue(sel, "value")); v != "" {
					return v
				}
			}
		}
	}
	re := regexp.MustCompile(`pwdDefaultEncryptSalt\s*=\s*["']([^"']{8,64})["']`)
	if m := re.FindStringSubmatch(body); len(m) > 1 {
		return m[1]
	}
	return ""
}

// submitDynamicCodeResponse posts the user-supplied dynamic/SMS/OTP code on the
// pending CAS session and resumes SSO traversal.
func submitDynamicCodeResponse(p *PendingAuthSession, dynamicCode string) (*http.Response, string, *goquery.Document, error) {
	if p == nil || p.Client == nil {
		return nil, "", nil, errors.New("当前没有待处理的二次验证会话")
	}
	code := strings.TrimSpace(dynamicCode)
	if code == "" {
		return nil, "", nil, errors.New("动态验证码不能为空")
	}
	data := url.Values{}
	for k, vals := range p.Fields {
		for _, v := range vals {
			data.Add(k, v)
		}
	}
	data.Set("username", strings.TrimSpace(p.Client.username))
	field := p.CodeField
	if field == "" {
		field = "dynamicCode"
	}
	data.Set(field, code)
	if p.Phone != "" && strings.TrimSpace(data.Get("phone")) == "" {
		data.Set("phone", p.Phone)
	}
	if p.Execution != "" {
		data.Set("execution", p.Execution)
	} else if !data.Has("execution") {
		data.Set("execution", "e1s2")
	}
	eventID := p.EventID
	if eventID == "" {
		eventID = "submit"
	}
	data.Set("_eventId", eventID)
	if eventID == "doubleSubmit" {
		// Align with NJFU CAS doubleSubmit form contract and preserve rememberMe
		// so the 7-day CASTGC ticket is requested across the 2FA step as well.
		data.Set("phone", p.Phone)
		data.Set("loginType", "2")
		doubleType := strings.TrimSpace(p.DoubleType)
		if doubleType == "" {
			doubleType = "1"
		}
		data.Set("type", doubleType)
		data.Set("submit", "登 录")
	}
	data.Set("rememberMe", "true")
	data.Set("rmShown", "1")

	action := p.FormAction
	if action == "" {
		action = p.PageURL
	}
	if !isAllowedCASFormAction(p.PageURL, action) {
		return nil, "", nil, errors.New("refusing to submit dynamic code to untrusted host")
	}
	log.Printf("[CAS 2FA] 提交动态码: action=%s field=%s event=%s\n", redactURLForLog(action), field, eventID)
	req, err := http.NewRequest("POST", action, strings.NewReader(data.Encode()))
	if err != nil {
		return nil, "", nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://uia.njfu.edu.cn")
	req.Header.Set("Referer", p.PageURL)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")

	resp, body, doc, err := p.Client.doReq(req)
	if err != nil {
		return nil, "", nil, err
	}
	return p.Client.completeSSOFrom(resp, body, doc, true)
}

// submitCaptchaResponse posts the user-supplied captcha code along with the
// encrypted CAS credentials and resumes SSO traversal.
func submitCaptchaResponse(p *PendingAuthSession, captchaCode string) (*http.Response, string, *goquery.Document, error) {
	if p == nil || p.Client == nil {
		return nil, "", nil, errors.New("当前没有待处理的图形验证码会话")
	}
	code := strings.TrimSpace(captchaCode)
	if code == "" {
		return nil, "", nil, errors.New("图形验证码不能为空")
	}
	data := url.Values{}
	for k, vals := range p.Fields {
		for _, v := range vals {
			data.Add(k, v)
		}
	}
	encPwd, err := encryptCasPassword(p.Client.password, p.Salt)
	if err != nil {
		return nil, "", nil, fmt.Errorf("encrypt CAS password: %w", err)
	}
	applyCasCommonFields(data, p.Salt != "")
	data.Set("username", strings.TrimSpace(p.Client.username))
	data.Set("password", encPwd)
	data.Set("captchaResponse", code)
	if data.Has("captcha") {
		data.Set("captcha", code)
	}
	action := p.FormAction
	if action == "" {
		action = p.PageURL
	}
	if !isAllowedCASFormAction(p.PageURL, action) {
		return nil, "", nil, errors.New("refusing to submit captcha credentials to untrusted host")
	}
	log.Printf("[CAS Captcha] 提交图形验证码登录: action=%s salt=%v\n", redactURLForLog(action), p.Salt != "")
	req, err := http.NewRequest("POST", action, strings.NewReader(data.Encode()))
	if err != nil {
		return nil, "", nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://uia.njfu.edu.cn")
	req.Header.Set("Referer", p.PageURL)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")

	resp, body, doc, err := p.Client.doReq(req)
	if err != nil {
		return nil, "", nil, err
	}
	return p.Client.completeSSOFrom(resp, body, doc, true)
}

func applyCasCommonFields(data url.Values, useAES bool) {
	if useAES {
		if !data.Has("lt") {
			data.Set("lt", "")
		}
		if !data.Has("dllt") {
			data.Set("dllt", "userNamePasswordLogin")
		}
	} else {
		data.Set("encrypted", "true")
		if strings.TrimSpace(data.Get("loginType")) == "" {
			data.Set("loginType", "1")
		}
	}
	if !data.Has("_eventId") || strings.TrimSpace(data.Get("_eventId")) == "" {
		data.Set("_eventId", "submit")
	}
	data.Set("rememberMe", "true")
	data.Set("rmShown", "1")
	if !data.Has("submit") {
		data.Set("submit", "登 录")
	}
}

func parseDocString(htmlStr string) *goquery.Document {
	doc, _ := goquery.NewDocumentFromReader(bytes.NewReader([]byte(htmlStr)))
	return doc
}

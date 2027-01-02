package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/PuerkitoBio/goquery"
)

// newClientUID returns a 32-hex clientUid matching what the CNKI JS frontend
// sends (real capture: "9137892a62e83ac6590676b562a9ffe7"). The old
// "slider-uuid-<ts>" prefix is a fingerprint that stands out across accounts.
func newClientUID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("slider-uuid-%d", time.Now().UnixMilli()) // 兜底，不应发生
	}
	return hex.EncodeToString(b)
}

// extractReturnURL pulls the (URL-unescaped) returnUrl query param out of a
// verify/home redirect URL or a -403 captcha message. The web/check body needs
// the decoded form (capture [16]: "...FY4=" while the URL has "...FY4%3D").
func extractReturnURL(captchaSource string) string {
	reReturn := regexp.MustCompile(`returnUrl=([^&]+)`)
	m := reReturn.FindStringSubmatch(captchaSource)
	if len(m) > 1 {
		if dec, err := url.QueryUnescape(m[1]); err == nil {
			return dec
		}
		return m[1]
	}
	return ""
}

// CnkiResult represents a single CNKI search result.
type CnkiResult struct {
	Title    string
	Authors  string
	Source   string
	Date     string
	URL      string
	Abstract string
	DOI      string
	Filename string
	DBName   string
	DBCode   string
}

// CnkiSearchPage represents one paginated CNKI search response.
type CnkiSearchPage struct {
	Results      []CnkiResult
	Total        int
	Page         int
	PageSize     int
	NextPage     int
	NextPageSize int
	HasMore      bool
}

var cnkiSearchTypeMap = map[string]string{
	"主题":  "SU",
	"篇名":  "TI",
	"关键词": "KY",
	"摘要":  "AB",
	"全文":  "FT",
	"作者":  "AU",
	"机构":  "AF",
}

func parseCnkiTotal(doc *goquery.Document) int {
	if doc == nil {
		return 0
	}
	reNum := regexp.MustCompile(`([\d,]+(?:\.\d+)?)\s*(万)?`)
	parseVal := func(s string) int {
		s = strings.TrimSpace(s)
		if s == "" {
			return 0
		}
		m := reNum.FindStringSubmatch(s)
		if len(m) < 2 {
			return 0
		}
		numStr := strings.ReplaceAll(m[1], ",", "")
		val, err := strconv.ParseFloat(numStr, 64)
		if err != nil || val < 0 {
			return 0
		}
		if len(m) > 2 && m[2] == "万" {
			val *= 10000
		}
		return int(val)
	}
	for _, sel := range []string{".pagerTitleCell em", "#countPageDiv em", ".total em"} {
		if txt := strings.TrimSpace(doc.Find(sel).First().Text()); txt != "" {
			if n := parseVal(txt); n > 0 {
				return n
			}
		}
	}
	for _, sel := range []string{"input#totalCount", "input[name='totalCount']", "input#count"} {
		if val, exists := doc.Find(sel).First().Attr("value"); exists {
			if n := parseVal(val); n > 0 {
				return n
			}
		}
	}
	if txt := strings.TrimSpace(doc.Find(".pagerTitleCell").First().Text()); txt != "" {
		reTotal := regexp.MustCompile(`共(?:找到|计)?\s*([\d,]+(?:\.\d+)?)\s*(万)?`)
		if m := reTotal.FindStringSubmatch(txt); len(m) >= 2 {
			if n := parseVal(m[0]); n > 0 {
				return n
			}
		}
		if n := parseVal(txt); n > 0 {
			return n
		}
	}
	return 0
}

func normalizeCnkiPageSize(n int) int {
	if n <= 10 {
		return 10
	}
	if n <= 20 {
		return 20
	}
	return 50
}

type cnkiTurnPageEntry struct {
	token     string
	updatedAt time.Time
}

// CnkiClient handles CNKI session management and search.
type CnkiClient struct {
	session   *http.Client
	turnMu    sync.Mutex
	turnPages map[string]cnkiTurnPageEntry
}

// NewCnkiClient creates a new CnkiClient with a default HTTP client.
func NewCnkiClient() *CnkiClient {
	jar, _ := newCookieJar()
	return &CnkiClient{
		session: &http.Client{
			Jar:       jar,
			Timeout:   30 * time.Second,
			Transport: newUTLSTransport(),
		},
	}
}

// ensureCnkiSession verifies the CNKI session or re-authenticates.
var cnkiSessionLock sync.Mutex
var captchaLock sync.Mutex
var lastCaptchaSolveTime time.Time

var cnkiDomains = []string{
	"https://kns.cnki.net",
	"https://bar.cnki.net",
	"https://docdown.cnki.net",
	"https://cnki.net",
	"https://fsso.cnki.net",
	"https://login.cnki.net",
	"https://au.cnki.net",
}

func (c *CnkiClient) injectCookiesFromMap(cookieMap map[string]interface{}) {
	for _, domainStr := range cnkiDomains {
		u, err := url.Parse(domainStr)
		if err != nil {
			continue
		}
		var cookies []*http.Cookie
		for k, v := range cookieMap {
			if vs, ok := v.(string); ok && vs != "" {
				cookies = append(cookies, &http.Cookie{
					Name:  k,
					Value: vs,
					Path:  "/",
				})
			}
		}
		c.session.Jar.SetCookies(u, cookies)
	}
}

func (c *CnkiClient) exportCookiesToMap() map[string]interface{} {
	cookieMap := make(map[string]interface{})
	for _, domainStr := range cnkiDomains {
		u, err := url.Parse(domainStr)
		if err != nil {
			continue
		}
		for _, ck := range c.session.Jar.Cookies(u) {
			if ck.Name != "" && ck.Value != "" {
				cookieMap[ck.Name] = ck.Value
			}
		}
	}
	return cookieMap
}

func (c *CnkiClient) ensureSession() error {
	cnkiSessionLock.Lock()
	defer cnkiSessionLock.Unlock()

	cfg := LoadConfig()
	u, _ := url.Parse("https://kns.cnki.net")

	// A usable CNKI session needs BOTH SID_kns_new and LID. LID is the login
	// token that lets us fetch article pages without clickWord captcha; without
	// it (e.g. config saved from a pre-fix build) every article page is blocked.
	hasSID, hasLID := false, false
	for _, cookie := range c.session.Jar.Cookies(u) {
		switch cookie.Name {
		case "SID_kns_new":
			hasSID = true
		case "LID":
			hasLID = true
		}
	}

	if !hasSID || !hasLID {
		if cookieMap, ok := cfg["cnki_cookies"].(map[string]interface{}); ok && len(cookieMap) > 0 {
			c.injectCookiesFromMap(cookieMap)
			// re-check after injecting config
			hasSID, hasLID = false, false
			for _, cookie := range c.session.Jar.Cookies(u) {
				switch cookie.Name {
				case "SID_kns_new":
					hasSID = true
				case "LID":
					hasLID = true
				}
			}
		}
	}

	// Validate the session is actually usable (responds and not forced to login or captcha).
	verifyAdvSearch := func() bool {
		req, err := http.NewRequest("GET", "https://kns.cnki.net/kns8s/AdvSearch", nil)
		if err != nil {
			return false
		}
		req.Header.Set("User-Agent", userAgent)
		resp, err := c.session.Do(req)
		if err != nil {
			return false
		}
		resp.Body.Close()
		finalURL := strings.ToLower(resp.Request.URL.String())
		return resp.StatusCode == 200 &&
			strings.Contains(finalURL, "kns.cnki.net") &&
			!strings.Contains(finalURL, "verify/home") &&
			!strings.Contains(finalURL, "login")
	}

	if hasSID && hasLID {
		if verifyAdvSearch() {
			return nil
		}
		// In-memory cookies may be older than a freshly-persisted login from another
		// client instance; reload from config.json and re-verify once before SSO.
		if cookieMap, ok := cfg["cnki_cookies"].(map[string]interface{}); ok && len(cookieMap) > 0 {
			cfgLID, _ := cookieMap["LID"].(string)
			cfgSID, _ := cookieMap["SID_kns_new"].(string)
			memLID, memSID := "", ""
			for _, ck := range c.session.Jar.Cookies(u) {
				if ck.Name == "LID" {
					memLID = ck.Value
				} else if ck.Name == "SID_kns_new" {
					memSID = ck.Value
				}
			}
			if cfgLID != "" && cfgSID != "" && (cfgLID != memLID || cfgSID != memSID) {
				c.injectCookiesFromMap(cookieMap)
				c.clearAllTurnPageTokens()
				if verifyAdvSearch() {
					return nil
				}
			}
		}
	}

	username, password := GetCredentials(cfg)
	if username == "" || password == "" {
		return fmt.Errorf("CNKI credentials not configured")
	}

	err := c.login(username, password)
	if err != nil {
		var chErr *AuthChallengeError
		if errors.As(err, &chErr) && chErr.Pending != nil {
			setPendingAuth(chErr.Pending)
		}
		return err
	}

	return c.persistCookies(username, password)
}

func (c *CnkiClient) persistCookies(username, password string) error {
	cookieMap := c.exportCookiesToMap()
	c.injectCookiesFromMap(cookieMap)
	if cnkiClient != nil && cnkiClient != c {
		cnkiClient.injectCookiesFromMap(cookieMap)
		cnkiClient.clearAllTurnPageTokens()
	}
	return UpdateConfig(func(cfg Config) error {
		cfg["cnki_cookies"] = cookieMap
		cfg["cnki_last_auth"] = time.Now().Format("2006-01-02 15:04:05")
		if username != "" && password != "" {
			SetCredentials(cfg, username, password)
		}
		return nil
	})
}

// ---- CNKI burst-control throttling ----
//
// CNKI trips frequency control on bursts from one session (handoff doc
// §3.2/§4.1): after enough rapid requests, search + detail fetches start
// redirecting to verify/home even with a valid LID. We serialize search POSTs
// and detail-page GETs process-wide with a minimum gap so concurrent tool
// calls can't hammer the shared session into a flag.

var (
	cnkiSearchMu     sync.Mutex
	lastCnkiSearchAt time.Time
	cnkiDetailMu     sync.Mutex
	lastCnkiDetailAt time.Time
)

const (
	cnkiSearchGap = 1500 * time.Millisecond
	cnkiDetailGap = 2 * time.Second
)

// throttleCnkiSearch sleeps until ≥cnkiSearchGap since the last search POST,
// then records the time. Call right before issuing a kns8s/brief/grid POST.
func throttleCnkiSearch() {
	cnkiSearchMu.Lock()
	defer cnkiSearchMu.Unlock()
	if wait := cnkiSearchGap - time.Since(lastCnkiSearchAt); wait > 0 {
		time.Sleep(wait)
	}
	lastCnkiSearchAt = time.Now()
}

// serializedDetailFetch runs fn (a detail-page GET) while holding the global
// detail-fetch lock, so detail fetches never overlap and are ≥cnkiDetailGap
// apart. This is the global throttle of handoff doc §4.1.
func serializedDetailFetch(fn func()) {
	cnkiDetailMu.Lock()
	defer cnkiDetailMu.Unlock()
	if wait := cnkiDetailGap - time.Since(lastCnkiDetailAt); wait > 0 {
		log.Printf("CNKI throttle: sleeping %v before detail fetch\n", wait)
		time.Sleep(wait)
	}
	lastCnkiDetailAt = time.Now()
	fn()
}

// reloginLock serializes re-logins and lets us reuse a very-recent fresh login.
var (
	reloginLock   sync.Mutex
	lastReloginAt time.Time
)

// reloginFresh performs a full re-login on a brand-new session and returns the
// fresh client. Used when CNKI frequency-control flags the current session
// (verify/home redirects even with a valid LID): a new login issues a new LID,
// which resets the per-session burst state (handoff doc §4.1).
//
// Re-logins are serialized process-wide; if one succeeded within the last 10s
// we reuse its freshly-persisted cookies instead of hammering the SSO endpoint
// with another login (which could itself trip the CAS needCaptcha guard).
func reloginFresh() (*CnkiClient, error) {
	reloginLock.Lock()
	defer reloginLock.Unlock()

	cfg := LoadConfig()
	u, _ := url.Parse("https://kns.cnki.net")

	// Reuse a fresh login that another goroutine just performed.
	if time.Since(lastReloginAt) < 10*time.Second {
		if cookieMap, ok := cfg["cnki_cookies"].(map[string]interface{}); ok && len(cookieMap) > 0 {
			fresh := NewCnkiClient()
			fresh.injectCookiesFromMap(cookieMap)
			log.Println("CNKI relogin: reusing cookies from recent fresh login")
			return fresh, nil
		}
	}

	username, password := GetCredentials(cfg)
	if username == "" || password == "" {
		return nil, fmt.Errorf("CNKI credentials not configured")
	}

	// Serialize against ensureSession's login too, so only one SSO login runs
	// at a time process-wide.
	cnkiSessionLock.Lock()
	defer cnkiSessionLock.Unlock()

	fresh := NewCnkiClient()
	if err := fresh.login(username, password); err != nil {
		var chErr *AuthChallengeError
		if errors.As(err, &chErr) && chErr.Pending != nil {
			setPendingAuth(chErr.Pending)
		}
		return nil, err
	}

	// Defensive: a successful login must yield an LID cookie.
	hasLID := false
	for _, ck := range fresh.session.Jar.Cookies(u) {
		if ck.Name == "LID" {
			hasLID = true
			break
		}
	}
	if !hasLID {
		return nil, fmt.Errorf("relogin did not produce an LID cookie")
	}

	cookieMap := fresh.exportCookiesToMap()
	fresh.injectCookiesFromMap(cookieMap)
	if cnkiClient != nil {
		cnkiClient.injectCookiesFromMap(cookieMap)
		cnkiClient.clearAllTurnPageTokens()
	}
	if err := UpdateConfig(func(cfg Config) error {
		cfg["cnki_cookies"] = cookieMap
		cfg["cnki_last_auth"] = time.Now().Format("2006-01-02 15:04:05")
		SetCredentials(cfg, username, password)
		return nil
	}); err != nil {
		log.Printf("CNKI relogin: failed to save config: %v\n", err)
	}
	lastReloginAt = time.Now()
	log.Println("CNKI relogin complete (fresh LID issued and injected across domains)")
	return fresh, nil
}

func (c *CnkiClient) login(username string, password string) error {
	log.Println("Authenticating CNKI via SSO...")

	loginClient := NewWosLoginClientWithJar(username, password, c.session.Jar)
	loginClient.service = "cnki"
	defer loginClient.client.CloseIdleConnections()

	req, _ := http.NewRequest("GET", "https://fsso.cnki.net", nil)
	req.Header.Set("User-Agent", userAgent)
	resp, err := loginClient.client.Do(req)
	if err != nil {
		return fmt.Errorf("initial GET fsso.cnki.net failed: %w", err)
	}
	resp.Body.Close()

	samlInitURL := "https://fsso.cnki.net/secure/default.aspx?entityid=" + url.QueryEscape(idpHost+"/idp/shibboleth")
	req, _ = http.NewRequest("GET", samlInitURL, nil)
	req.Header.Set("User-Agent", userAgent)
	resp, err = loginClient.client.Do(req)
	if err != nil {
		return fmt.Errorf("CNKI SSO trigger failed: %w", err)
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	resp.Body.Close()

	finalURL := resp.Request.URL.String()
	// CARSI's discovery service is a JavaScript page in a browser. A plain
	// HTTP client does not execute that JavaScript, so select our institution
	// explicitly and submit the SAML return request ourselves.
	if strings.Contains(strings.ToLower(finalURL), "ds.carsi.edu.cn") {
		log.Printf("CNKI CARSI discovery detected; selecting IdP %s\n", idpHost+"/idp/shibboleth")
		resp, err = selectCnkiIdentityProvider(loginClient.client, finalURL, idpHost+"/idp/shibboleth")
		if err != nil {
			return fmt.Errorf("CNKI CARSI IdP selection failed: %w", err)
		}
		body, _ = io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		resp.Body.Close()
		finalURL = resp.Request.URL.String()
	}
	doc, _ := goquery.NewDocumentFromReader(bytes.NewReader(body))
	resp, _, finalDoc, err := loginClient.completeSSO(resp, string(body), doc)
	if err != nil {
		var chErr *AuthChallengeError
		if errors.As(err, &chErr) && chErr.Pending != nil {
			chErr.Pending.Service = "cnki"
			chErr.Pending.CnkiClient = c
			return chErr
		}
		return fmt.Errorf("CNKI SSO failed: %w", err)
	}

	return c.finishLoginAfterSSOWithClient(resp, finalDoc, loginClient)
}

func (c *CnkiClient) finishLoginAfterSSO(resp *http.Response, finalDoc *goquery.Document) error {
	return c.finishLoginAfterSSOWithClient(resp, finalDoc, nil)
}

func (c *CnkiClient) finishLoginAfterSSOWithClient(resp *http.Response, finalDoc *goquery.Document, loginClient *WosLoginClient) error {
	if resp == nil || resp.Request == nil {
		return errors.New("empty CNKI SSO response")
	}
	finalURL := resp.Request.URL.String()
	if isCasDynamicCodePage(finalURL, finalDoc) {
		if loginClient == nil {
			cfg := LoadConfig()
			user, pwd := GetCredentials(cfg)
			loginClient = NewWosLoginClientWithJar(user, pwd, c.session.Jar)
		}
		loginClient.service = "cnki"
		loginClient.client.Jar = c.session.Jar
		p := buildDynamicPending(loginClient, finalURL, finalDoc)
		p.CnkiClient = c
		return &AuthChallengeError{Pending: p}
	}
	if isCasLoginPage(finalURL, finalDoc) {
		msg := casLoginErrorMessage(finalDoc)
		if msg == "" {
			msg = "unknown error"
		}
		return fmt.Errorf("CNKI CAS login failed: %s", msg)
	}

	reqKNS, _ := http.NewRequest("GET", "https://kns.cnki.net/kns8s/AdvSearch", nil)
	reqKNS.Header.Set("User-Agent", userAgent)
	respKNS, err := c.session.Do(reqKNS)
	if err == nil {
		respKNS.Body.Close()
	}

	reqFSSO, _ := http.NewRequest("GET", "https://fsso.cnki.net/secure/default.aspx", nil)
	reqFSSO.Header.Set("User-Agent", userAgent)
	reqFSSO.Header.Set("Referer", "https://fsso.cnki.net/Shibboleth.sso/SAML2/POST")
	if respF, errF := c.session.Do(reqFSSO); errF == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(respF.Body, 4<<20))
		respF.Body.Close()
		log.Println("CNKI fsso callback done (LID/Ecp_ClientId acquired)")
	}

	var tracker *ssoCookieTracker
	if loginClient != nil {
		tracker = loginClient.cookieTracker
	}
	captureSSOCookiesWithTracker(c.session.Jar, tracker)

	cookieMap := c.exportCookiesToMap()
	lid, _ := cookieMap["LID"].(string)
	if strings.TrimSpace(lid) == "" {
		return errors.New("CNKI SSO 回调完成但未获取到有效 LID 登录凭证，请检查网络或重新登录")
	}
	log.Println("CNKI login successful!")
	return nil
}

// selectCnkiIdentityProvider completes the CARSI discovery step that is
// normally performed by the browser-side login JavaScript. The return URL and
// RelayState are generated per request, so they must be taken from the DS URL
// rather than reconstructed from constants.
func isAllowedCARSIReturnURL(raw string) bool {
	if isCNKIURL(raw) {
		return true
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return h == "carsi.edu.cn" || strings.HasSuffix(h, ".carsi.edu.cn") || h == "idp-lib.njfu.edu.cn"
}

func selectCnkiIdentityProvider(client *http.Client, discoveryURL, entityID string) (*http.Response, error) {
	dsURL, err := url.Parse(discoveryURL)
	if err != nil {
		return nil, fmt.Errorf("invalid discovery URL: %w", err)
	}
	returnURL := dsURL.Query().Get("return")
	if returnURL == "" {
		return nil, fmt.Errorf("discovery URL has no return parameter")
	}
	if !isAllowedCARSIReturnURL(returnURL) {
		return nil, fmt.Errorf("disallowed CARSI discovery return URL")
	}
	returnParsed, err := url.Parse(returnURL)
	if err != nil {
		return nil, fmt.Errorf("invalid discovery return URL: %w", err)
	}

	form := url.Values{}
	form.Set("entityID", entityID)
	form.Set("SAMLDS", "1")
	if target := returnParsed.Query().Get("target"); target != "" {
		form.Set("target", target)
	}

	req, err := http.NewRequest("POST", returnURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Referer", discoveryURL)
	return client.Do(req)
}

func decodeBoundedImage(raw []byte, maxDim, maxPixels int) (image.Image, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxDim || cfg.Height > maxDim || int64(cfg.Width)*int64(cfg.Height) > int64(maxPixels) {
		return nil, fmt.Errorf("image dimensions %dx%d exceed safe limits", cfg.Width, cfg.Height)
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	return img, err
}

// solveCaptcha solves CNKI slider captcha using image processing.
// Pure Go port of the Python OpenCV-based solver (_solve_slider + _do_captcha_verify).
func solveCaptcha(session *http.Client, ident, captchaID string) bool {
	log.Printf("Triggering CAPTCHA bypass for ident=%s, captchaId=%s\n", ident, captchaID)

	referer := fmt.Sprintf("https://kns.cnki.net/verify/home?captchaType=blockPuzzle&ident=%s&captchaId=%s", ident, captchaID)

	dataGet := map[string]interface{}{
		"captchaType": "blockPuzzle",
		"clientUid":   newClientUID(),
		"ident":       ident,
		"captchaId":   captchaID,
		"ts":          time.Now().UnixMilli(),
	}

	jsonData, _ := json.Marshal(dataGet)
	req, errReq := http.NewRequest("POST", "https://kns.cnki.net/verify-api/get", bytes.NewBuffer(jsonData))
	if errReq != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json;charset=UTF-8")
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Origin", "https://kns.cnki.net")
	req.Header.Set("Referer", referer)

	resp, err := session.Do(req)
	if err != nil {
		log.Println("Captcha get failed:", err)
		return false
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))

	var result map[string]interface{}
	json.Unmarshal(body, &result)

	data, ok := result["data"].(map[string]interface{})
	if !ok {
		log.Println("Captcha data missing")
		return false
	}

	bgB64, _ := data["originalImageBase64"].(string)
	sliderB64, _ := data["jigsawImageBase64"].(string)
	token, _ := data["token"].(string)
	secretKey, _ := data["secretKey"].(string)
	if secretKey == "" && len(token) >= 16 {
		secretKey = token[:16]
	}

	if bgB64 == "" || sliderB64 == "" || secretKey == "" {
		log.Println("Captcha images or secretKey missing")
		return false
	}

	bgBytes, err := base64.StdEncoding.DecodeString(bgB64)
	if err != nil {
		log.Println("Failed to decode bg image:", err)
		return false
	}
	sliderBytes, err := base64.StdEncoding.DecodeString(sliderB64)
	if err != nil {
		log.Println("Failed to decode slider image:", err)
		return false
	}

	bgImg, err := decodeBoundedImage(bgBytes, 2048, 1_000_000)
	if err != nil {
		log.Println("Failed to decode bg image format:", err)
		return false
	}
	sliderImg, err := decodeBoundedImage(sliderBytes, 2048, 1_000_000)
	if err != nil {
		log.Println("Failed to decode slider image format:", err)
		return false
	}

	offsetX := solveSliderOffset(bgImg, sliderImg)
	log.Printf("Computed slider offset: %d\n", offsetX)

	for _, adj := range []int{0, 1, -1, 2, -2, 3, -3} {
		x := offsetX + adj
		pointStr := fmt.Sprintf(`{"x":%d,"y":5.0}`, x)
		encrypted := encryptAESECB(pointStr, secretKey)
		if encrypted == "" {
			continue
		}

		checkData := map[string]interface{}{
			"captchaType": "blockPuzzle",
			"pointJson":   encrypted,
			"token":       token,
			"ident":       ident,
			"captchaId":   captchaID,
			"clientUid":   newClientUID(),
			"ts":          time.Now().UnixMilli(),
		}

		checkJSON, _ := json.Marshal(checkData)
		reqCheck, errReq := http.NewRequest("POST", "https://kns.cnki.net/verify-api/web/check", bytes.NewBuffer(checkJSON))
		if errReq != nil {
			continue
		}
		reqCheck.Header.Set("Content-Type", "application/json;charset=UTF-8")
		reqCheck.Header.Set("User-Agent", userAgent)
		reqCheck.Header.Set("Origin", "https://kns.cnki.net")
		reqCheck.Header.Set("Referer", referer)

		respCheck, err := session.Do(reqCheck)
		if err != nil {
			continue
		}
		bodyCheck, _ := io.ReadAll(io.LimitReader(respCheck.Body, 1<<20))
		respCheck.Body.Close()

		var checkResult map[string]interface{}
		json.Unmarshal(bodyCheck, &checkResult)
		if success, ok := checkResult["success"].(bool); ok && success {
			log.Printf("CAPTCHA bypass success with offset %d\n", x)
			return true
		}
		time.Sleep(500 * time.Millisecond)
	}

	log.Println("CAPTCHA bypass failed after all attempts")
	return false
}

// encryptAESECB encrypts text with AES ECB mode (used for CNKI captcha).
func encryptAESECB(text, key string) string {
	block, err := aes.NewCipher([]byte(key))
	if err != nil {
		return ""
	}
	padLen := aes.BlockSize - len(text)%aes.BlockSize
	padded := []byte(text)
	for i := 0; i < padLen; i++ {
		padded = append(padded, byte(padLen))
	}
	encrypted := make([]byte, len(padded))
	for i := 0; i < len(padded); i += aes.BlockSize {
		block.Encrypt(encrypted[i:i+aes.BlockSize], padded[i:i+aes.BlockSize])
	}
	return base64.StdEncoding.EncodeToString(encrypted)
}

// pointListJSON renders a list of click points as the clickWord pointJson payload.
func pointListJSON(points [][2]int) string {
	parts := make([]string, 0, len(points))
	for _, p := range points {
		parts = append(parts, fmt.Sprintf(`{"x":%d,"y":%d}`, p[0], p[1]))
	}
	return "[" + strings.Join(parts, ",") + "]"
}

// runClickWordSolver shells out to the Python clickWord solver.
// Returns click points in word-list order.
func runClickWordSolver(imgBytes []byte, wordList []string) ([][2]int, error) {
	if len(wordList) == 0 || len(wordList) > 16 {
		return nil, fmt.Errorf("invalid clickword wordList length: %d", len(wordList))
	}
	safeWords := make([]string, 0, len(wordList))
	for _, w := range wordList {
		w = strings.TrimSpace(w)
		if w == "" || len([]rune(w)) > 16 || strings.HasPrefix(w, "-") {
			return nil, fmt.Errorf("rejected unsafe clickword wordList token")
		}
		safeWords = append(safeWords, w)
	}

	pyCmd := os.Getenv("CNKI_PYTHON")
	if pyCmd == "" {
		pyCmd = "python"
	}
	// locate the solver script: CNKI_SOLVER_DIR env, executable dir, then cwd
	solverPath := ""
	if d := os.Getenv("CNKI_SOLVER_DIR"); d != "" {
		candidate := filepath.Join(d, "clickword_solver.py")
		if fi, err := os.Stat(candidate); err == nil && !fi.IsDir() {
			solverPath = candidate
		}
	}
	if solverPath == "" {
		if exe, err := os.Executable(); err == nil {
			candidate := filepath.Join(filepath.Dir(exe), "clickword_solver.py")
			if fi, err := os.Stat(candidate); err == nil && !fi.IsDir() {
				solverPath = candidate
			}
		}
	}
	if solverPath == "" {
		if cwd, err := os.Getwd(); err == nil {
			candidate := filepath.Join(cwd, "clickword_solver.py")
			if fi, err := os.Stat(candidate); err == nil && !fi.IsDir() {
				solverPath = candidate
			}
		}
	}
	if solverPath == "" {
		return nil, fmt.Errorf("clickword_solver.py not found")
	}

	tmp, err := os.CreateTemp("", "clickword_*.jpg")
	if err != nil {
		return nil, err
	}
	imgPath := tmp.Name()
	defer os.Remove(imgPath)
	if _, err := tmp.Write(imgBytes); err != nil {
		tmp.Close()
		return nil, err
	}
	tmp.Close()

	args := append([]string{solverPath, imgPath}, safeWords...)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, pyCmd, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("clickword solver failed: %v\n%s", err, string(out))
	}

	// locate CLICKPOINTS_JSON= line
	var raw string
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(line, "CLICKPOINTS_JSON=") {
			raw = strings.TrimPrefix(line, "CLICKPOINTS_JSON=")
			break
		}
	}
	if raw == "" {
		return nil, fmt.Errorf("no CLICKPOINTS_JSON in solver output:\n%s", string(out))
	}
	var points [][2]int
	if err := json.Unmarshal([]byte(raw), &points); err != nil {
		return nil, fmt.Errorf("bad click points JSON %q: %v", raw, err)
	}
	if len(points) == 0 {
		return nil, fmt.Errorf("solver produced no points: %s", raw)
	}
	return points, nil
}

// solveClickWord solves the CNKI clickWord (点选文字) captcha end-to-end:
// fetch challenge -> OCR points via Python solver -> AES-ECB encrypt -> check.
// returnUrl is required by web/check (capture [16]); it is the decoded
// returnUrl query param from the verify/home redirect that triggered the
// challenge. Without it the server rejects with 6111.
func solveClickWord(session *http.Client, ident, captchaID, returnUrl string) bool {
	log.Printf("Triggering clickWord CAPTCHA solve for ident=%s, captchaId=%s\n", ident, captchaID)

	referer := fmt.Sprintf("https://kns.cnki.net/verify/home?captchaType=clickWord&ident=%s&captchaId=%s", ident, captchaID)
	if returnUrl != "" {
		referer += "&returnUrl=" + url.QueryEscape(returnUrl)
	}
	dataGet := map[string]interface{}{
		"captchaType": "clickWord",
		"clientUid":   newClientUID(),
		"ident":       ident,
		"captchaId":   captchaID,
		"ts":          time.Now().UnixMilli(),
	}
	jsonData, _ := json.Marshal(dataGet)
	req, _ := http.NewRequest("POST", "https://kns.cnki.net/verify-api/get", bytes.NewBuffer(jsonData))
	req.Header.Set("Content-Type", "application/json;charset=UTF-8")
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Origin", "https://kns.cnki.net")
	req.Header.Set("Referer", referer)

	resp, err := session.Do(req)
	if err != nil {
		log.Println("clickWord get failed:", err)
		return false
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))

	var result map[string]interface{}
	if err := json.Unmarshal(body, &result); err != nil {
		log.Printf("clickWord get bad JSON: %v (%s)\n", err, truncateRunes(string(body), 220))
		return false
	}
	data, ok := result["data"].(map[string]interface{})
	if !ok {
		log.Printf("clickWord data missing: %s\n", truncateRunes(string(body), 220))
		return false
	}

	bgB64, _ := data["originalImageBase64"].(string)
	token, _ := data["token"].(string)
	// The real secretKey is issued independently in the verify-api/get response.
	// token[:16] does NOT decrypt the real pointJson (verified against capture);
	// do not fall back to it — retry with a fresh challenge instead.
	secretKey, _ := data["secretKey"].(string)
	if secretKey == "" {
		log.Printf("clickWord secretKey missing, retry new challenge\n")
		return false
	}
	if bgB64 == "" {
		log.Printf("clickWord data incomplete (no image): %s\n", truncateRunes(string(body), 220))
		return false
	}

	imgBytes, err := base64.StdEncoding.DecodeString(bgB64)
	if err != nil {
		log.Println("clickWord decode image failed:", err)
		return false
	}

	var wordList []string
	if words, ok := data["wordList"].([]interface{}); ok {
		for _, w := range words {
			if s, ok := w.(string); ok {
				wordList = append(wordList, s)
			}
		}
	}
	if len(wordList) == 0 {
		log.Printf("clickWord wordList empty: %s\n", truncateRunes(string(body), 220))
		return false
	}
	log.Printf("clickWord wordList: %v\n", wordList)

	points, err := runClickWordSolver(imgBytes, wordList)
	if err != nil {
		log.Println(err)
		return false
	}
	log.Printf("clickWord points: %v\n", points)

	encrypted := encryptAESECB(pointListJSON(points), secretKey)
	// Body mirrors the real manual submission (capture [16]) field-for-field:
	// captchaType, pointJson, token, ident, returnUrl, captchaId. The browser
	// sends no clientUid/ts here, so we don't either.
	checkData := map[string]interface{}{
		"captchaType": "clickWord",
		"pointJson":   encrypted,
		"token":       token,
		"ident":       ident,
		"returnUrl":   returnUrl,
		"captchaId":   captchaID,
	}
	checkJSON, _ := json.Marshal(checkData)
	reqCheck, _ := http.NewRequest("POST", "https://kns.cnki.net/verify-api/web/check", bytes.NewBuffer(checkJSON))
	reqCheck.Header.Set("Content-Type", "application/json;charset=UTF-8")
	reqCheck.Header.Set("User-Agent", userAgent)
	reqCheck.Header.Set("Origin", "https://kns.cnki.net")
	reqCheck.Header.Set("Referer", referer)

	respCheck, err := session.Do(reqCheck)
	if err != nil {
		log.Println("clickWord check failed:", err)
		return false
	}
	defer respCheck.Body.Close()
	bodyCheck, _ := io.ReadAll(io.LimitReader(respCheck.Body, 1<<20))
	var checkResult map[string]interface{}
	json.Unmarshal(bodyCheck, &checkResult)
	if success, ok := checkResult["success"].(bool); ok && success {
		log.Printf("clickWord CAPTCHA bypass success!\n")
		return true
	}
	log.Printf("clickWord check rejected: %s\n", truncateRunes(string(bodyCheck), 220))
	return false
}

// Search performs a CNKI literature search and returns up to limit results.
func (c *CnkiClient) Search(query, searchType string, limit int) ([]CnkiResult, error) {
	page, err := c.SearchMultiPage(query, searchType, limit)
	if err != nil {
		return nil, err
	}
	return page.Results, nil
}

// SearchMultiPage aggregates sequential CNKI pages up to limit (max 100) while
// preserving the true Total hit count and HasMore flag reported by CNKI.
func (c *CnkiClient) SearchMultiPage(query, searchType string, limit int) (CnkiSearchPage, error) {
	if limit <= 0 {
		limit = 10
	}
	if limit > 100 {
		limit = 100
	}
	pageSize := normalizeCnkiPageSize(limit)
	var all []CnkiResult
	total := 0
	lastHasMore := false
	lastPage := 0
	for page := 1; len(all) < limit && page <= 10; page++ {
		res, err := c.SearchPage(query, searchType, page, pageSize)
		if err != nil {
			if len(all) > 0 {
				break
			}
			return CnkiSearchPage{}, err
		}
		lastPage = page
		if res.Total > total {
			total = res.Total
		}
		lastHasMore = res.HasMore
		if len(res.Results) == 0 {
			break
		}
		all = append(all, res.Results...)
		if !res.HasMore {
			break
		}
	}
	truncated := len(all) > limit
	if truncated {
		all = all[:limit]
	}
	hasMore := lastHasMore || truncated
	if total > 0 {
		hasMore = len(all) < total
	}
	nextPage := lastPage + 1
	if truncated && lastPage > 0 {
		// Last fetched page was partially truncated to respect limit; resume from it so no records are skipped.
		nextPage = lastPage
	}
	return CnkiSearchPage{
		Results:      all,
		Total:        total,
		Page:         1,
		PageSize:     len(all),
		NextPage:     nextPage,
		NextPageSize: pageSize,
		HasMore:      hasMore,
	}, nil
}

func extractCnkiTurnPageToken(doc *goquery.Document) string {
	if doc == nil {
		return ""
	}
	if v, ok := doc.Find("input#hidTurnPage, input[name='hidTurnPage']").First().Attr("value"); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

func isCnkiVeriCodeHTML(htmlStr string) bool {
	return strings.Contains(htmlStr, `name="vericodeForm"`) ||
		strings.Contains(htmlStr, `/kns8s/brief/verifycode`)
}

func (c *CnkiClient) cacheTurnPageToken(key, token string) {
	if key == "" || token == "" {
		return
	}
	c.turnMu.Lock()
	if c.turnPages == nil {
		c.turnPages = make(map[string]cnkiTurnPageEntry)
	}
	c.turnPages[key] = cnkiTurnPageEntry{token: token, updatedAt: time.Now()}
	// Keep cache bounded.
	if len(c.turnPages) > 64 {
		cutoff := time.Now().Add(-15 * time.Minute)
		for k, v := range c.turnPages {
			if v.updatedAt.Before(cutoff) {
				delete(c.turnPages, k)
			}
		}
	}
	c.turnMu.Unlock()
}

func (c *CnkiClient) getTurnPageToken(key string) string {
	c.turnMu.Lock()
	defer c.turnMu.Unlock()
	if c.turnPages == nil {
		return ""
	}
	entry, ok := c.turnPages[key]
	if !ok || time.Since(entry.updatedAt) > 10*time.Minute {
		return ""
	}
	return entry.token
}

func (c *CnkiClient) clearTurnPageToken(key string) {
	c.turnMu.Lock()
	if c.turnPages != nil {
		delete(c.turnPages, key)
	}
	c.turnMu.Unlock()
}

func (c *CnkiClient) clearAllTurnPageTokens() {
	c.turnMu.Lock()
	c.turnPages = nil
	c.turnMu.Unlock()
}

func buildCnkiGridPayload(encodedQJ string, page, reqPageSize int, turnPage string) string {
	sf := url.QueryEscape("资源范围：总库")
	if page > 1 && turnPage != "" {
		return fmt.Sprintf("boolSearch=false&QueryJson=%s&pageNum=%d&curpage=%d&CurPage=%d&pageSize=%d&RecordsCntPerPage=%d&sortField=&sortType=&dstyle=listmode&productStr=&aside=&searchFrom=%s&subject=&language=&uniplatform=&turnpage=%s",
			encodedQJ, page, page, page, reqPageSize, reqPageSize, sf, url.QueryEscape(turnPage))
	}
	return fmt.Sprintf("boolSearch=true&QueryJson=%s&pageNum=%d&pageSize=%d&sortField=&sortType=&dstyle=listmode&productStr=&aside=&searchFrom=%s&subject=&language=&uniplatform=&CurPage=%d",
		encodedQJ, page, reqPageSize, sf, page)
}

// SearchPage executes one paginated CNKI search request and parses total hit count.
func (c *CnkiClient) SearchPage(query, searchType string, page, pageSize int) (CnkiSearchPage, error) {
	if page <= 0 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = 20
	}
	reqPageSize := normalizeCnkiPageSize(pageSize)
	if err := c.ensureSession(); err != nil {
		return CnkiSearchPage{}, err
	}

	stCode, ok := cnkiSearchTypeMap[searchType]
	if !ok {
		stCode = searchType
	}
	turnKey := stCode + "|" + query + "|" + strconv.Itoa(reqPageSize)

	turnToken := ""
	if page > 1 {
		turnToken = c.getTurnPageToken(turnKey)
		if turnToken == "" {
			// CNKI kns8s requires boolSearch=false + hidTurnPage token from page 1
			// when requesting page 2+; otherwise it returns an inline vericodeForm.
			p1, err := c.searchPageOnce(query, stCode, 1, pageSize, reqPageSize, "", turnKey)
			if err != nil {
				return CnkiSearchPage{}, err
			}
			if p1.Total == 0 && len(p1.Results) == 0 {
				return CnkiSearchPage{Page: page, PageSize: reqPageSize}, nil
			}
			turnToken = c.getTurnPageToken(turnKey)
			if turnToken == "" {
				return CnkiSearchPage{}, fmt.Errorf("知网第 1 页未返回翻页令牌（hidTurnPage），无法安全翻至第 %d 页", page)
			}
		}
	}

	res, err := c.searchPageOnce(query, stCode, page, pageSize, reqPageSize, turnToken, turnKey)
	if err != nil && page > 1 && turnToken != "" && strings.Contains(err.Error(), "翻页令牌可能已失效") {
		// Cached hidTurnPage may have expired; refresh once via page 1 and retry.
		c.clearTurnPageToken(turnKey)
		if _, p1Err := c.searchPageOnce(query, stCode, 1, pageSize, reqPageSize, "", turnKey); p1Err == nil {
			if fresh := c.getTurnPageToken(turnKey); fresh != "" {
				return c.searchPageOnce(query, stCode, page, pageSize, reqPageSize, fresh, turnKey)
			}
		}
	}
	return res, err
}

func classifyCnkiSearchRedirectError(finalURL string) error {
	lower := strings.ToLower(strings.TrimSpace(finalURL))
	if strings.Contains(lower, "verify/home") {
		return fmt.Errorf("知网检索触发安全验证页（verify/home），请稍后重试或重新登录刷新会话")
	}
	if strings.Contains(lower, "login.cnki.net") || strings.Contains(lower, "/login") {
		return fmt.Errorf("知网会话已失效并跳转至登录页，请重新登录 CNKI")
	}
	return nil
}

func (c *CnkiClient) searchPageOnce(query, stCode string, page, pageSize, reqPageSize int, turnPage, turnKey string) (CnkiSearchPage, error) {
	// Serialize search POSTs process-wide (burst control).
	throttleCnkiSearch()

	queryJSON := map[string]interface{}{
		"Platform": "",
		"Resource": "CROSSDB",
		"Classid":  "WD0FTY92",
		"Products": "",
		"QNode": map[string]interface{}{
			"QGroup": []map[string]interface{}{
				{
					"Key":   "Subject",
					"Title": "",
					"Logic": 0,
					"Items": []map[string]interface{}{
						{
							"Field":    stCode,
							"Value":    query,
							"Operator": "TOPRANK",
							"Logic":    0,
							"Title":    "检索项",
						},
					},
					"ChildItems": []interface{}{},
				},
			},
		},
		"ExScope":    1,
		"SearchType": 2,
		"Rlang":      "CHINESE",
		"KuaKuCode":  "YSTT4HG0,LSTPFY1C,EMRPGLPA,JUP3MUPD,MPMFIG1A,WQ0UVIAA,BLZOG7CK,PWFIRAGL,NN3FJMUV,NLBO1Z6R",
		"Expands":    map[string]interface{}{},
		"View":       "changeDBCh",
		"SearchFrom": 1,
	}
	qjBytes, _ := json.Marshal(queryJSON)
	encodedQJ := url.QueryEscape(string(qjBytes))
	payload := buildCnkiGridPayload(encodedQJ, page, reqPageSize, turnPage)

	var body []byte
	var err error
	var resp *http.Response

	var currentCaptchaID string
	for attempt := 0; attempt < 4; attempt++ {
		targetURL := "https://kns.cnki.net/kns8s/brief/grid"
		if currentCaptchaID != "" {
			targetURL += "?captchaId=" + currentCaptchaID
		}
		req, errReq := http.NewRequest("POST", targetURL, strings.NewReader(payload))
		if errReq != nil {
			return CnkiSearchPage{}, errReq
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=UTF-8")
		req.Header.Set("User-Agent", userAgent)
		req.Header.Set("Origin", "https://kns.cnki.net")
		req.Header.Set("Referer", "https://kns.cnki.net/kns8s/defaultresult/index?kw="+url.QueryEscape(query))

		resp, err = c.session.Do(req)
		if err != nil {
			return CnkiSearchPage{}, err
		}

		body, _ = io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		resp.Body.Close()

		finalURL := resp.Request.URL.String()

		// Detect captcha: either HTML redirect to verify/home, or JSON -403 with captcha URL in message
		captchaSource := ""
		if strings.Contains(finalURL, "verify/home") {
			captchaSource = finalURL
		} else if resp.StatusCode == 403 {
			// Try to parse JSON body for captcha URL
			var jsonResp struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			}
			if jsonErr := json.Unmarshal(body, &jsonResp); jsonErr == nil && jsonResp.Code == -403 {
				captchaSource = jsonResp.Message
			} else {
				captchaSource = string(body)
			}
		}

		if captchaSource != "" && strings.Contains(captchaSource, "captchaType=blockPuzzle") {
			captchaLock.Lock()
			needsCaptcha := true
			if time.Since(lastCaptchaSolveTime) < 5*time.Second {
				needsCaptcha = false
			}

			if needsCaptcha {
				reIdent := regexp.MustCompile(`ident=([a-zA-Z0-9]+)`)
				reCaptchaID := regexp.MustCompile(`captchaId=([a-zA-Z0-9\-]+)`)

				mIdent := reIdent.FindStringSubmatch(captchaSource)
				mCaptchaID := reCaptchaID.FindStringSubmatch(captchaSource)
				if len(mIdent) > 1 && len(mCaptchaID) > 1 {
					currentCaptchaID = mCaptchaID[1]
					solved := false
					for c_attempt := 0; c_attempt < 3; c_attempt++ {
						if solveCaptcha(c.session, mIdent[1], currentCaptchaID) {
							solved = true
							break
						}
						log.Printf("Captcha attempt %d failed, retrying with new image...\n", c_attempt+1)
						time.Sleep(500 * time.Millisecond)
					}
					if solved {
						lastCaptchaSolveTime = time.Now()
						cm := c.exportCookiesToMap()
						_ = UpdateConfig(func(cfg Config) error {
							cfg["cnki_cookies"] = cm
							return nil
						})
					} else {
						log.Println("CAPTCHA bypass failed after all attempts")
					}
				}
			}
			captchaLock.Unlock()

			time.Sleep(3 * time.Second)
			continue
		} else if captchaSource != "" && strings.Contains(captchaSource, "captchaType=clickWord") {
			captchaLock.Lock()
			needsCaptcha := true
			if time.Since(lastCaptchaSolveTime) < 5*time.Second {
				needsCaptcha = false
			}

			if needsCaptcha {
				reIdent := regexp.MustCompile(`ident=([a-zA-Z0-9]+)`)
				reCaptchaID := regexp.MustCompile(`captchaId=([a-zA-Z0-9\-]+)`)
				mIdent := reIdent.FindStringSubmatch(captchaSource)
				mCaptchaID := reCaptchaID.FindStringSubmatch(captchaSource)
				if len(mIdent) > 1 && len(mCaptchaID) > 1 {
					currentCaptchaID = mCaptchaID[1]
					returnUrl := extractReturnURL(captchaSource)
					solved := false
					for c_attempt := 0; c_attempt < 3; c_attempt++ {
						if solveClickWord(c.session, mIdent[1], currentCaptchaID, returnUrl) {
							solved = true
							break
						}
						log.Printf("clickWord attempt %d failed, retrying with new image...\n", c_attempt+1)
						time.Sleep(800 * time.Millisecond)
					}
					if solved {
						lastCaptchaSolveTime = time.Now()
						cm := c.exportCookiesToMap()
						_ = UpdateConfig(func(cfg Config) error {
							cfg["cnki_cookies"] = cm
							return nil
						})
					} else {
						log.Println("clickWord CAPTCHA bypass failed after all attempts")
					}
				}
			}
			captchaLock.Unlock()
			time.Sleep(2 * time.Second)
			continue
		}

		// Non-captcha response (200 OK or non-retryable HTTP error like 429/5xx):
		// stop immediately instead of hammering CNKI with zero backoff.
		break
	}

	if resp != nil && resp.StatusCode != http.StatusOK {
		return CnkiSearchPage{}, fmt.Errorf("CNKI search returned HTTP %d", resp.StatusCode)
	}
	if resp != nil && resp.Request != nil && resp.Request.URL != nil {
		if redirErr := classifyCnkiSearchRedirectError(resp.Request.URL.String()); redirErr != nil {
			return CnkiSearchPage{}, redirErr
		}
	}

	if len(body) == 0 {
		return CnkiSearchPage{}, fmt.Errorf("empty response body")
	}

	bodyStr := string(body)
	if isCnkiVeriCodeHTML(bodyStr) {
		log.Printf("[CNKI Search] 翻页/检索触发验证码页面 (query=%q, type=%s, page=%d, len=%d)\n", query, stCode, page, len(body))
		return CnkiSearchPage{}, fmt.Errorf("知网返回了翻页图形验证码（vericodeForm），请重试或返回第 1 页重新检索")
	}

	doc, _ := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if tok := extractCnkiTurnPageToken(doc); tok != "" {
		c.cacheTurnPageToken(turnKey, tok)
	}
	total := parseCnkiTotal(doc)
	rows := doc.Find("table.result-table-list tbody tr")
	if rows.Length() == 0 {
		if noMsg := strings.TrimSpace(doc.Find("p.no-content").First().Text()); noMsg != "" {
			log.Printf("[CNKI Search] 未返回结果表格 (query=%q, type=%s, page=%d, len=%d, msg=%q)\n", query, stCode, page, len(body), noMsg)
			if page > 1 {
				return CnkiSearchPage{}, fmt.Errorf("知网翻页令牌可能已失效（%s）", noMsg)
			}
		} else if !strings.Contains(bodyStr, "result-table-list") {
			log.Printf("[CNKI Search] 响应缺少结果表格 (query=%q, type=%s, page=%d, HTTP=%d, len=%d)\n", query, stCode, page, resp.StatusCode, len(body))
		}
	}

	var results []CnkiResult
	rows.Each(func(i int, s *goquery.Selection) {
		if len(results) >= pageSize {
			return
		}
		titleElem := s.Find("td.name a")
		if titleElem.Length() == 0 {
			return
		}
		title := strings.TrimSpace(titleElem.Text())
		href, _ := titleElem.Attr("href")

		var authors []string
		s.Find("td.author a").Each(func(_ int, a *goquery.Selection) {
			authors = append(authors, strings.TrimSpace(a.Text()))
		})

		source := ""
		if srcElem := s.Find("td.source a"); srcElem.Length() > 0 {
			source = strings.TrimSpace(srcElem.Text())
		}

		date := ""
		if dateElem := s.Find("td.date"); dateElem.Length() > 0 {
			date = strings.TrimSpace(dateElem.Text())
		}

		// Extract article metadata from data-* attributes on the row
		filename, _ := s.Attr("data-filename")
		dbname, _ := s.Attr("data-dbname")
		dbcode, _ := s.Attr("data-dbcode")

		// Try to parse filename from href if not in data attr
		if filename == "" {
			reFilename := regexp.MustCompile(`[Ff]ile[Nn]ame=([A-Z0-9]+)`)
			if m := reFilename.FindStringSubmatch(href); len(m) > 1 {
				filename = m[1]
			}
		}

		// Extract DOI from the result row
		doi := ""
		if doiElem := s.Find(".doi a, [data-doi]"); doiElem.Length() > 0 {
			doi = strings.TrimSpace(doiElem.Text())
			if doi == "" {
				doi, _ = doiElem.Attr("data-doi")
			}
		}

		// Extract abstract snippet
		abstract := ""
		if absElem := s.Find(".abstract, .desc, p.abstract, .brief"); absElem.Length() > 0 {
			abstract = strings.TrimSpace(absElem.Text())
		}

		resultURL := strings.TrimSpace(href)
		if resultURL == "" || strings.HasPrefix(strings.ToLower(resultURL), "javascript:") {
			resultURL = ""
		} else if strings.HasPrefix(resultURL, "//") {
			resultURL = "https:" + resultURL
		} else if strings.HasPrefix(resultURL, "/") {
			resultURL = "https://kns.cnki.net" + resultURL
		} else if !strings.HasPrefix(resultURL, "http://") && !strings.HasPrefix(resultURL, "https://") {
			resultURL = "https://kns.cnki.net/kns8s/" + resultURL
		}

		results = append(results, CnkiResult{
			Title:    title,
			Authors:  strings.Join(authors, "; "),
			Source:   source,
			Date:     date,
			URL:      resultURL,
			Abstract: abstract,
			DOI:      doi,
			Filename: filename,
			DBName:   dbname,
			DBCode:   dbcode,
		})
	})

	hasMore := false
	if total > 0 {
		hasMore = page*reqPageSize < total
	} else {
		hasMore = len(results) >= reqPageSize
	}
	return CnkiSearchPage{
		Results:  results,
		Total:    total,
		Page:     page,
		PageSize: reqPageSize,
		HasMore:  hasMore,
	}, nil
}

// GetArticleDetail fetches detailed info for a single article by title search.
// This avoids the clickWord-protected abstract page entirely.
func (c *CnkiClient) GetArticleDetail(title string) (*CnkiResult, error) {
	// Search by title (exact phrase match via TI field)
	results, err := c.Search(title, "TI", 1)
	if err != nil {
		// Fallback to topic search
		results, err = c.Search(title, "SU", 1)
		if err != nil {
			return nil, err
		}
	}
	if len(results) == 0 {
		return nil, fmt.Errorf("article not found")
	}
	return &results[0], nil
}

// FetchDetailPageHTML retrieves the HTML of a CNKI article abstract page, handling captcha if encountered.
func (c *CnkiClient) FetchDetailPageHTML(urlStr string) (string, error) {
	if !isCNKIURL(urlStr) {
		return "", fmt.Errorf("refusing to fetch non-CNKI URL")
	}
	if err := c.ensureSession(); err != nil {
		return "", err
	}

	var body []byte
	var finalURL string
	var resp *http.Response
	var err error

	serializedDetailFetch(func() {
		req, errReq := http.NewRequest("GET", urlStr, nil)
		if errReq != nil {
			err = errReq
			return
		}
		req.Header.Set("User-Agent", userAgent)
		req.Header.Set("Accept", "text/html,application/xhtml+xml,*/*;q=0.8")
		req.Header.Set("Referer", "https://kns.cnki.net/kns8s/defaultresult/index")

		resp, err = c.session.Do(req)
		if err != nil {
			return
		}
		body, _ = io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		resp.Body.Close()
		finalURL = resp.Request.URL.String()
	})

	if err != nil {
		return "", err
	}

	blocked := strings.Contains(finalURL, "verify/home") || (resp != nil && resp.StatusCode == 403) ||
		strings.Contains(string(body), "/verify/cnki.ico")

	if blocked {
		unlockedCaptchaMu.Lock()
		knownCap, known := unlockedCaptcha[urlStr]
		unlockedCaptchaMu.Unlock()
		if known && knownCap != "" {
			sep := "&"
			if !strings.Contains(urlStr, "?") {
				sep = "?"
			}
			req2, errReq2 := http.NewRequest("GET", urlStr+sep+"captchaId="+knownCap, nil)
			if errReq2 == nil {
				req2.Header.Set("User-Agent", userAgent)
				req2.Header.Set("Accept", "text/html,application/xhtml+xml,*/*;q=0.8")
				req2.Header.Set("Referer", "https://kns.cnki.net/kns8s/defaultresult/index")
				if resp2, err2 := c.session.Do(req2); err2 == nil {
					b2, _ := io.ReadAll(io.LimitReader(resp2.Body, 16<<20))
					resp2.Body.Close()
					f2 := resp2.Request.URL.String()
					if resp2.StatusCode == 200 && !strings.Contains(f2, "verify/home") {
						return string(b2), nil
					}
				}
			}
		}
	}

	for round := 0; blocked && round < 5; round++ {
		if round > 0 {
			req, errReq := http.NewRequest("GET", urlStr, nil)
			if errReq != nil {
				break
			}
			req.Header.Set("User-Agent", userAgent)
			req.Header.Set("Accept", "text/html,application/xhtml+xml,*/*;q=0.8")
			req.Header.Set("Referer", "https://kns.cnki.net/kns8s/defaultresult/index")
			resp, err = c.session.Do(req)
			if err != nil {
				break
			}
			body, _ = io.ReadAll(io.LimitReader(resp.Body, 16<<20))
			resp.Body.Close()
			finalURL = resp.Request.URL.String()
			if !strings.Contains(finalURL, "verify/home") {
				blocked = false
				break
			}
		}

		captchaSource := finalURL
		if !strings.Contains(captchaSource, "captchaType=") && resp != nil && resp.StatusCode == 403 {
			var jsonResp struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			}
			if jsonErr := json.Unmarshal(body, &jsonResp); jsonErr == nil && jsonResp.Code == -403 {
				captchaSource = jsonResp.Message
			} else {
				captchaSource = string(body)
			}
		}

		reType := regexp.MustCompile(`captchaType=([a-zA-Z]+)`)
		reIdent := regexp.MustCompile(`ident=([a-zA-Z0-9]+)`)
		reCap := regexp.MustCompile(`captchaId=([a-zA-Z0-9\-]+)`)
		mType := reType.FindStringSubmatch(captchaSource)
		mIdent := reIdent.FindStringSubmatch(captchaSource)
		mCap := reCap.FindStringSubmatch(captchaSource)

		solved := false
		if len(mType) > 1 && len(mIdent) > 1 && len(mCap) > 1 {
			captchaID := mCap[1]
			if mType[1] == "clickWord" {
				solved = solveClickWord(c.session, mIdent[1], captchaID, extractReturnURL(captchaSource))
			} else if mType[1] == "blockPuzzle" {
				solved = solveCaptcha(c.session, mIdent[1], captchaID)
			}
		}

		if !solved {
			continue
		}

		if len(mCap) > 1 {
			unlockedCaptchaMu.Lock()
			if len(unlockedCaptcha) >= 256 {
				unlockedCaptcha = make(map[string]string)
			}
			unlockedCaptcha[urlStr] = mCap[1]
			unlockedCaptchaMu.Unlock()
		}

		req2, errReq2 := http.NewRequest("GET", urlStr, nil)
		if errReq2 != nil {
			break
		}
		req2.Header.Set("User-Agent", userAgent)
		req2.Header.Set("Accept", "text/html,application/xhtml+xml,*/*;q=0.8")
		req2.Header.Set("Referer", "https://kns.cnki.net/kns8s/defaultresult/index")
		resp2, err2 := c.session.Do(req2)
		if err2 == nil {
			b2, _ := io.ReadAll(io.LimitReader(resp2.Body, 16<<20))
			resp2.Body.Close()
			f2 := resp2.Request.URL.String()
			if resp2.StatusCode == 200 && !strings.Contains(f2, "verify/home") {
				body = b2
				blocked = false
				break
			}
		}
	}

	if blocked {
		return "", fmt.Errorf("article page protected by captcha and automatic bypass was unsuccessful")
	}
	if resp != nil && resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("CNKI detail page returned HTTP %d", resp.StatusCode)
	}
	if redirErr := classifyCnkiSearchRedirectError(finalURL); redirErr != nil {
		return "", redirErr
	}

	return string(body), nil
}

// ExtractDownloadLinks extracts PDF, CAJ, and other download URLs from CNKI abstract HTML.
func ExtractDownloadLinks(htmlContent string) (pdfLink string, cajLink string, allLinks []string) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(htmlContent))
	if err != nil {
		return "", "", nil
	}

	normalizeURL := func(raw string) string {
		raw = strings.TrimSpace(raw)
		if raw == "" || strings.HasPrefix(raw, "javascript:") {
			return ""
		}
		if strings.HasPrefix(raw, "//") {
			return "https:" + raw
		}
		if strings.HasPrefix(raw, "/") {
			if strings.HasPrefix(strings.ToLower(raw), "/bar/") || strings.HasPrefix(strings.ToLower(raw), "/download") {
				return "https://bar.cnki.net" + raw
			}
			return "https://kns.cnki.net" + raw
		}
		return raw
	}

	doc.Find("a#pdfDown, a[name='pdfDown']").Each(func(_ int, s *goquery.Selection) {
		if href, ok := s.Attr("href"); ok && pdfLink == "" {
			pdfLink = normalizeURL(href)
		}
	})

	doc.Find("a#cajDown, a[name='cajDown']").Each(func(_ int, s *goquery.Selection) {
		if href, ok := s.Attr("href"); ok && cajLink == "" {
			cajLink = normalizeURL(href)
		}
	})

	doc.Find("a").Each(func(_ int, s *goquery.Selection) {
		href, ok := s.Attr("href")
		if !ok {
			return
		}
		norm := normalizeURL(href)
		if norm == "" {
			return
		}
		text := strings.TrimSpace(s.Text())
		id, _ := s.Attr("id")

		if strings.Contains(norm, "bar/download/order") || strings.Contains(norm, "docdown.cnki.net") || strings.Contains(norm, "download") {
			allLinks = append(allLinks, norm)
			if pdfLink == "" && (strings.Contains(text, "PDF") || strings.Contains(strings.ToLower(id), "pdf")) {
				pdfLink = norm
			}
			if cajLink == "" && (strings.Contains(text, "CAJ") || strings.Contains(strings.ToLower(id), "caj")) {
				cajLink = norm
			}
		}
	})

	return pdfLink, cajLink, allLinks
}

// ParseContentDispositionFilename extracts and decodes the filename from Content-Disposition header.
func ParseContentDispositionFilename(headerVal string) string {
	if headerVal == "" {
		return ""
	}

	// 1. Check RFC 5987 / UTF-8: filename*=utf-8''... or filename*=UTF-8''...
	reUTF8 := regexp.MustCompile(`(?i)filename\*\s*=\s*(?:utf-8''|UTF-8'')([^;]+)`)
	if m := reUTF8.FindStringSubmatch(headerVal); len(m) > 1 {
		raw := strings.Trim(strings.TrimSpace(m[1]), `"'`)
		if unescaped, err := url.PathUnescape(raw); err == nil && unescaped != "" {
			return sanitizeFilename(unescaped)
		}
		return sanitizeFilename(raw)
	}

	// 2. Check standard filename="..." or filename=...
	reStd := regexp.MustCompile(`(?i)filename\s*=\s*("([^"]+)"|([^;]+))`)
	if m := reStd.FindStringSubmatch(headerVal); len(m) > 1 {
		raw := m[2]
		if raw == "" {
			raw = m[3]
		}
		raw = strings.Trim(strings.TrimSpace(raw), `"'`)
		if unescaped, err := url.PathUnescape(raw); err == nil && unescaped != "" {
			return sanitizeFilename(unescaped)
		}
		return sanitizeFilename(raw)
	}

	return ""
}

func sanitizeFilename(name string) string {
	name = strings.TrimSpace(name)
	var b strings.Builder
	b.Grow(len(name))
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			b.WriteByte('_')
			continue
		}
		switch r {
		case '\\', '/', ':', '*', '?', '"', '<', '>', '|':
			b.WriteByte('_')
		default:
			b.WriteRune(r)
		}
	}
	return strings.Trim(b.String(), ". ")
}

func sanitizeCookieHeaderValue(v string) string {
	var b strings.Builder
	b.Grow(len(v))
	for i := 0; i < len(v); i++ {
		ch := v[i]
		if ch <= 0x1f || ch == 0x7f || ch == ';' {
			continue
		}
		b.WriteByte(ch)
	}
	return b.String()
}

func redactURLForLog(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "<invalid-url>"
	}
	if u.RawQuery != "" {
		return u.Scheme + "://" + u.Host + u.Path + "?<redacted>"
	}
	return u.Scheme + "://" + u.Host + u.Path
}

func (c *CnkiClient) buildDownloadCookieHeader() string {
	cookieMap := make(map[string]interface{})
	cfg := LoadConfig()
	if diskMap, ok := cfg["cnki_cookies"].(map[string]interface{}); ok {
		for k, v := range diskMap {
			if vs, ok2 := v.(string); ok2 && vs != "" {
				cookieMap[k] = vs
			}
		}
	}
	// Overlay live in-memory jar cookies so freshly refreshed sessions work even
	// when config.json has an empty {} map or older values.
	for k, v := range c.exportCookiesToMap() {
		if vs, ok := v.(string); ok && vs != "" {
			cookieMap[k] = vs
		}
	}

	lid, _ := cookieMap["LID"].(string)
	clientID, _ := cookieMap["Ecp_ClientId"].(string)
	sidKns, _ := cookieMap["SID_kns_new"].(string)
	kns2, _ := cookieMap["KNS2COOKIE"].(string)

	loginStuts, _ := cookieMap["Ecp_LoginStuts"].(string)
	if loginStuts == "" {
		loginStuts = `{"IsAutoLogin":false,"UserName":"sh0291","ShowName":"%E5%8D%97%E4%BA%AC%E6%9E%97%E4%B8%9A%E5%A4%A7%E5%AD%A6","UserType":"bk","BShowName":"","r":"vczXAG","Members":[]}`
	}

	notFirst, _ := cookieMap["Ecp_notFirstLogin"].(string)
	if notFirst == "" {
		notFirst = "vczXAG"
	}

	sessionVal, _ := cookieMap["Ecp_session"].(string)
	if sessionVal == "" {
		sessionVal = "1"
	}

	expireDate := time.Now().Add(30 * 24 * time.Hour).Format("2006-01-02 15:04:05")
	linID := fmt.Sprintf("LinID=%s&ot=%s", sanitizeCookieHeaderValue(lid), time.Now().Add(30*24*time.Hour).Format("02/01/2006 15:04:05"))

	return fmt.Sprintf("LID=%s; Ecp_ClientId=%s; Ecp_LoginStuts=%s; Ecp_notFirstLogin=%s; Ecp_session=%s; c_m_LinID=%s; c_m_expire=%s; SID_kns_new=%s; KNS2COOKIE=%s",
		sanitizeCookieHeaderValue(lid), sanitizeCookieHeaderValue(clientID), sanitizeCookieHeaderValue(loginStuts),
		sanitizeCookieHeaderValue(notFirst), sanitizeCookieHeaderValue(sessionVal), sanitizeCookieHeaderValue(linID),
		expireDate, sanitizeCookieHeaderValue(sidKns), sanitizeCookieHeaderValue(kns2))
}

// DownloadPaper downloads a verified PDF to the download sandbox.
func (c *CnkiClient) DownloadPaper(ctx context.Context, targetURL, subfolder, defaultFilename string) (savedRelPath, savedAbsPath, actualFilename string, fileSize int64, err error) {
	if err := ctx.Err(); err != nil {
		return "", "", "", 0, err
	}
	if err = c.ensureSession(); err != nil {
		return "", "", "", 0, fmt.Errorf("ensure session failed: %w", err)
	}

	htmlContent, err := c.FetchDetailPageHTML(targetURL)
	if err != nil {
		return "", "", "", 0, fmt.Errorf("fetch detail page failed: %w", err)
	}

	pdfLink, cajLink, allLinks := ExtractDownloadLinks(htmlContent)
	downloadURL := pdfLink
	if downloadURL == "" {
		downloadURL = cajLink
	}
	if downloadURL == "" && len(allLinks) > 0 {
		downloadURL = allLinks[0]
	}
	if downloadURL == "" {
		return "", "", "", 0, fmt.Errorf("未能从该文献详情页提取到下载链接（可能该文献无全文下载权限或非期刊文章）")
	}

	log.Printf("[CNKI Download] Selected download URL: %s\n", redactURLForLog(downloadURL))

	if !isCNKIURL(downloadURL) {
		return "", "", "", 0, fmt.Errorf("unexpected CNKI download host")
	}

	rawCookies := c.buildDownloadCookieHeader()

	safeCNKIDial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(addr)
		if err != nil {
			host = addr
		}
		h := strings.Trim(strings.ToLower(host), "[]")
		if h == "cnki.net" || strings.HasSuffix(h, ".cnki.net") || h == "cnki.com.cn" || strings.HasSuffix(h, ".cnki.com.cn") {
			dialer := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
			return dialer.DialContext(ctx, network, addr)
		}
		return safeDownloadDialContext(ctx, network, addr)
	}
	dlTransport := newUTLSTransportWithDialer(safeCNKIDial)
	downloadClient := &http.Client{
		Transport: dlTransport,
		Timeout:   90 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return fmt.Errorf("stopped after 10 redirects")
			}
			if isCNKIURL(req.URL.String()) {
				req.Header.Set("Cookie", rawCookies)
				req.Header.Set("Referer", targetURL)
			} else {
				if err := validateDownloadURL(req.Context(), req.URL.String()); err != nil {
					return fmt.Errorf("blocked unsafe download redirect: %w", err)
				}
				req.Header.Del("Cookie")
				req.Header.Del("Referer")
			}
			req.Header.Set("User-Agent", userAgent)
			return nil
		},
	}
	defer downloadClient.CloseIdleConnections()

	req, errReq := http.NewRequestWithContext(ctx, "GET", downloadURL, nil)
	if errReq != nil {
		return "", "", "", 0, errReq
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Referer", targetURL)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,*/*;q=0.8")
	req.Header.Set("Cookie", rawCookies)

	resp, err := downloadClient.Do(req)
	if err != nil {
		return "", "", "", 0, fmt.Errorf("download request failed: %w", err)
	}
	defer resp.Body.Close()

	paper, err := savePDFResponse(resp, subfolder, defaultFilename)
	if err != nil {
		log.Printf("[CNKI Download] Save failed: %v (HTTP %d, Content-Type=%s)\n", err, resp.StatusCode, resp.Header.Get("Content-Type"))
		return "", "", "", 0, err
	}
	log.Printf("[CNKI Download] Saved PDF %s (%s)\n", paper.RelativePath, FormatFileSize(paper.SizeBytes))
	return paper.RelativePath, paper.FilePath, paper.Filename, paper.SizeBytes, nil
}

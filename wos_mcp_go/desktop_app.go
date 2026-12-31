package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/windows"
	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

//go:embed all:frontend/dist
var desktopAssets embed.FS

// SSEManager owns the local MCP SSE server lifecycle so the desktop UI can
// display real status and toggle it cleanly.
type SSEManager struct {
	mu      sync.Mutex
	running bool
	addr    string
	srv     *server.SSEServer
	errMsg  string
}

var sseManager = &SSEManager{}

func (m *SSEManager) Start() error {
	m.mu.Lock()
	if m.running {
		m.mu.Unlock()
		return nil
	}
	cfg := LoadConfig()
	port := getInt(cfg, "port", 5000)
	if port <= 0 || port > 65535 {
		port = 5000
	}
	listenPublic, _ := cfg["listen_public"].(bool)
	host := "127.0.0.1"
	if listenPublic {
		host = "0.0.0.0"
	}
	addr := fmt.Sprintf("%s:%d", host, port)
	sseSrv := server.NewSSEServer(setupServer())
	m.srv = sseSrv
	m.addr = addr
	m.running = true
	m.errMsg = ""
	m.mu.Unlock()

	go func() {
		log.Printf("[SSE] Starting SSE server on http://%s/sse\n", addr)
		err := sseSrv.Start(addr)
		m.mu.Lock()
		if m.srv == sseSrv {
			m.running = false
			if err != nil && !errors.Is(err, http.ErrServerClosed) {
				m.errMsg = err.Error()
				log.Printf("[SSE] Server stopped with error: %v\n", err)
			} else {
				log.Println("[SSE] Server stopped.")
			}
		}
		m.mu.Unlock()
		emitDesktopEvent("app:status", nil)
	}()
	return nil
}

func (m *SSEManager) Stop() error {
	m.mu.Lock()
	srv := m.srv
	m.srv = nil
	m.running = false
	m.mu.Unlock()
	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		return srv.Shutdown(ctx)
	}
	return nil
}

func (m *SSEManager) Status() (bool, string, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.running, m.addr, m.errMsg
}

var (
	desktopCtxMu sync.RWMutex
	desktopCtx   context.Context
)

func emitDesktopEvent(name string, payload any) {
	desktopCtxMu.RLock()
	ctx := desktopCtx
	desktopCtxMu.RUnlock()
	if ctx != nil {
		wailsRuntime.EventsEmit(ctx, name, payload)
	}
}

// DesktopApp exposes native Go backend capabilities to the WebView2 UI.
type DesktopApp struct {
	ctx context.Context
}

func NewDesktopApp() *DesktopApp {
	return &DesktopApp{}
}

func (a *DesktopApp) startup(ctx context.Context) {
	a.ctx = ctx
	desktopCtxMu.Lock()
	desktopCtx = ctx
	desktopCtxMu.Unlock()

	setLogEmitter(func(entry LogEntry) {
		emitDesktopEvent("app:log", entry)
	})

	if err := sseManager.Start(); err != nil {
		log.Printf("[Desktop] Failed to start SSE server: %v\n", err)
	}
	go backgroundMaintainer()
	log.Println("[Desktop] WOS & CNKI Academic Native Client started.")
}

func (a *DesktopApp) shutdown(ctx context.Context) {
	setLogEmitter(nil)
	_ = sseManager.Stop()
	desktopCtxMu.Lock()
	desktopCtx = nil
	desktopCtxMu.Unlock()
	log.Println("[Desktop] Shutting down cleanly.")
}

// --- DTOs ---

type ServiceStatus struct {
	Name        string `json:"name"`
	LoggedIn    bool   `json:"logged_in"`
	Valid       bool   `json:"valid"`
	TokenHint   string `json:"token_hint"`
	LastAuth    string `json:"last_auth"`
	CookieCount int    `json:"cookie_count"`
}

type AuthStatusResult struct {
	Username    string         `json:"username"`
	HasPassword bool           `json:"has_password"`
	WoS         ServiceStatus  `json:"wos"`
	CNKI        ServiceStatus  `json:"cnki"`
	Paused      string         `json:"paused_reason,omitempty"`
	Challenge   *AuthChallenge `json:"challenge,omitempty"`
}

type SettingsPayload struct {
	Username       string   `json:"username"`
	Password       string   `json:"password"`
	HasPassword    bool     `json:"has_password"`
	Port           int      `json:"port"`
	ListenPublic   bool     `json:"listen_public"`
	DownloadPath   string   `json:"download_path"`
	LocalPDFRoots  []string `json:"local_pdf_roots"`
	UnpaywallEmail string   `json:"unpaywall_email"`
	ConfigPath     string   `json:"config_path"`
	DownloadAbsDir string   `json:"download_abs_dir"`
	LogFilePath    string   `json:"log_file_path"`
}

type SnapshotResult struct {
	SSERunning    bool             `json:"sse_running"`
	SSEAddr       string           `json:"sse_addr"`
	SSEURL        string           `json:"sse_url"`
	SSEError      string           `json:"sse_error,omitempty"`
	SSEPortInUse  bool             `json:"sse_port_in_use"`
	Auth          AuthStatusResult `json:"auth"`
	PaperCount    int              `json:"paper_count"`
	PaperSizeText string           `json:"paper_size_text"`
	PaperBytes    int64            `json:"paper_bytes"`
	Version       string           `json:"version"`
}

type ActionResult struct {
	OK        bool           `json:"ok"`
	Message   string         `json:"message"`
	Mobile    string         `json:"mobile,omitempty"`
	Challenge *AuthChallenge `json:"challenge,omitempty"`
}

type SearchPaperItem struct {
	Title    string `json:"title"`
	Authors  string `json:"authors"`
	Source   string `json:"source"`
	Date     string `json:"date"`
	DOI      string `json:"doi"`
	WoSID    string `json:"wos_id"`
	URL      string `json:"url"`
	Abstract string `json:"abstract"`
}

func makeCallToolRequest(args map[string]any) mcp.CallToolRequest {
	req := mcp.CallToolRequest{}
	req.Params.Arguments = args
	return req
}

func maskSecret(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if len(s) <= 8 {
		return "****"
	}
	return s[:4] + "••••" + s[len(s)-4:]
}

func currentAuthStatus(verifyLive bool) AuthStatusResult {
	cfg := LoadConfig()
	user, pwd := GetCredentials(cfg)

	wosSID := getStr(cfg, "wos_sid")
	wosCookies := map[string]string{}
	for k, v := range getMap(cfg, "wos_cookies") {
		if vs, ok := v.(string); ok {
			wosCookies[k] = vs
		}
	}
	wosValid := false
	if verifyLive && wosSID != "" {
		wosValid = verifyWosSession(wosSID, wosCookies)
	} else if wosSID != "" {
		wosValid = true
	}

	cnkiMap := getMap(cfg, "cnki_cookies")
	cnkiLID, _ := cnkiMap["LID"].(string)
	cnkiSID, _ := cnkiMap["SID_kns_new"].(string)
	cnkiLogged := cnkiLID != "" && cnkiSID != ""
	cnkiValid := cnkiLogged
	if verifyLive && cnkiLogged {
		cli := NewCnkiClient()
		cli.injectCookiesFromMap(cnkiMap)
		req, _ := http.NewRequest("GET", "https://kns.cnki.net/kns8s/AdvSearch", nil)
		req.Header.Set("User-Agent", userAgent)
		resp, err := cli.session.Do(req)
		if err == nil {
			resp.Body.Close()
			cnkiValid = resp.StatusCode == 200 && strings.Contains(resp.Request.URL.String(), "kns.cnki.net")
		} else {
			cnkiValid = false
		}
	}

	var ch *AuthChallenge
	if p := getPendingAuth(); p != nil {
		ch = p.ToPublic()
	}

	return AuthStatusResult{
		Username:    user,
		HasPassword: pwd != "",
		WoS: ServiceStatus{
			Name:        "Web of Science",
			LoggedIn:    wosSID != "",
			Valid:       wosValid,
			TokenHint:   maskSecret(wosSID),
			LastAuth:    getStr(cfg, "wos_last_auth"),
			CookieCount: len(wosCookies),
		},
		CNKI: ServiceStatus{
			Name:        "CNKI 中国知网",
			LoggedIn:    cnkiLogged,
			Valid:       cnkiValid,
			TokenHint:   maskSecret(cnkiLID),
			LastAuth:    getStr(cfg, "cnki_last_auth"),
			CookieCount: len(cnkiMap),
		},
		Paused:    getAuthPaused(),
		Challenge: ch,
	}
}

func (a *DesktopApp) GetSnapshot() SnapshotResult {
	running, addr, errMsg := sseManager.Status()
	files, _ := ListSandboxFiles("")
	var count int
	var totalBytes int64
	for _, f := range files {
		if !f.IsDir {
			count++
			totalBytes += f.Size
		}
	}
	displayURL := "http://" + addr + "/sse"
	if strings.HasPrefix(addr, "0.0.0.0:") {
		displayURL = "http://127.0.0.1:" + strings.TrimPrefix(addr, "0.0.0.0:") + "/sse"
	}
	portInUse := strings.Contains(strings.ToLower(errMsg), "only one usage") ||
		strings.Contains(strings.ToLower(errMsg), "address already in use")
	return SnapshotResult{
		SSERunning:    running,
		SSEAddr:       addr,
		SSEURL:        displayURL,
		SSEError:      errMsg,
		SSEPortInUse:  portInUse,
		Auth:          currentAuthStatus(false),
		PaperCount:    count,
		PaperSizeText: FormatFileSize(totalBytes),
		PaperBytes:    totalBytes,
		Version:       "1.2.0-desktop",
	}
}

func (a *DesktopApp) GetDashboard(rangeKey string) DashboardData {
	return BuildDashboardData(rangeKey)
}

func (a *DesktopApp) GetSettings() SettingsPayload {
	cfg := LoadConfig()
	user, pwd := GetCredentials(cfg)
	listenPublic, _ := cfg["listen_public"].(bool)
	dp := getStr(cfg, "download_path")
	if dp == "" {
		dp = "download"
	}
	return SettingsPayload{
		Username:       user,
		Password:       "",
		HasPassword:    pwd != "",
		Port:           getInt(cfg, "port", 5000),
		ListenPublic:   listenPublic,
		DownloadPath:   dp,
		LocalPDFRoots:  getStringSlice(cfg, "local_pdf_roots"),
		UnpaywallEmail: getStr(cfg, "unpaywall_email"),
		ConfigPath:     ConfigPath,
		DownloadAbsDir: downloadDir,
		LogFilePath:    filepath.Join(filepath.Dir(ConfigPath), "debug.log"),
	}
}

func (a *DesktopApp) SaveSettings(req SettingsPayload) ActionResult {
	cfg := LoadConfig()
	_, existingPwd := GetCredentials(cfg)
	newPwd := req.Password
	if newPwd == "" {
		newPwd = existingPwd
	}
	if req.Username != "" || req.Password != "" {
		SetCredentials(cfg, strings.TrimSpace(req.Username), newPwd)
		// Clear pause reason so user can retry immediately with updated credentials.
		setAuthPaused("")
	}
	if req.Port > 0 && req.Port <= 65535 {
		cfg["port"] = req.Port
	}
	cfg["listen_public"] = req.ListenPublic
	if strings.TrimSpace(req.DownloadPath) != "" {
		dp := strings.TrimSpace(req.DownloadPath)
		cfg["download_path"] = dp
		if !filepath.IsAbs(dp) {
			dp = filepath.Join(filepath.Dir(ConfigPath), dp)
		}
		downloadDir = dp
		_ = os.MkdirAll(downloadDir, 0755)
	}
	if req.LocalPDFRoots != nil {
		clean := []string{}
		for _, r := range req.LocalPDFRoots {
			if t := strings.TrimSpace(r); t != "" {
				clean = append(clean, t)
			}
		}
		cfg["local_pdf_roots"] = clean
	}
	cfg["unpaywall_email"] = strings.TrimSpace(req.UnpaywallEmail)

	if err := SaveConfig(cfg); err != nil {
		return ActionResult{OK: false, Message: "保存配置失败: " + err.Error()}
	}
	log.Println("[Settings] 配置已更新并保存到 config.json")
	emitDesktopEvent("app:status", nil)
	return ActionResult{OK: true, Message: "设置已保存（如修改了端口或监听地址，请重启 SSE 服务生效）"}
}

func (a *DesktopApp) ToggleSSEServer(enable bool) ActionResult {
	if enable {
		if err := sseManager.Start(); err != nil {
			return ActionResult{OK: false, Message: "启动 SSE 服务失败: " + err.Error()}
		}
		emitDesktopEvent("app:status", nil)
		return ActionResult{OK: true, Message: "MCP SSE 服务已启动"}
	}
	if err := sseManager.Stop(); err != nil {
		return ActionResult{OK: false, Message: "停止 SSE 服务失败: " + err.Error()}
	}
	emitDesktopEvent("app:status", nil)
	return ActionResult{OK: true, Message: "MCP SSE 服务已停止"}
}

func (a *DesktopApp) GetAuthStatus(verifyLive bool) AuthStatusResult {
	return currentAuthStatus(verifyLive)
}

func (a *DesktopApp) StartLogin(service string) ActionResult {
	start := time.Now()
	cfg := LoadConfig()
	username, password := GetCredentials(cfg)
	if strings.TrimSpace(username) == "" || password == "" {
		return ActionResult{OK: false, Message: "请先在统一认证或服务设置中填写学号/工号与密码"}
	}
	clearPendingAuth()
	setAuthPaused("")

	if service == "" {
		service = "all"
	}

	loginWoS := func(continueAll bool) ActionResult {
		client := NewWosLoginClient(username, password)
		sid, cookies, err := client.Login()
		if err != nil {
			var chErr *AuthChallengeError
			if errors.As(err, &chErr) && chErr.Pending != nil {
				chErr.Pending.Service = "wos"
				chErr.Pending.ContinueAll = continueAll
				setPendingAuth(chErr.Pending)
				pub := chErr.Pending.ToPublic()
				RecordActivity("auth", "wos", "WoS 统一认证等待验证", chErr.Error(), time.Since(start).Milliseconds(), "pending")
				emitDesktopEvent("auth:challenge", pub)
				return ActionResult{OK: false, Message: chErr.Error(), Challenge: pub}
			}
			setAuthPaused(err.Error())
			RecordActivity("auth", "wos", "WoS 登录失败", err.Error(), time.Since(start).Milliseconds(), "error")
			return ActionResult{OK: false, Message: "WoS 登录失败: " + err.Error()}
		}
		persistWosSession(username, password, sid, cookies)
		RecordActivity("auth", "wos", "WoS 登录成功", "SID: "+maskSecret(sid), time.Since(start).Milliseconds(), "ok")
		return ActionResult{OK: true, Message: "Web of Science 登录成功"}
	}

	loginCNKI := func() ActionResult {
		c := NewCnkiClient()
		if err := c.login(username, password); err != nil {
			var chErr *AuthChallengeError
			if errors.As(err, &chErr) && chErr.Pending != nil {
				chErr.Pending.Service = "cnki"
				chErr.Pending.ContinueAll = false
				setPendingAuth(chErr.Pending)
				pub := chErr.Pending.ToPublic()
				RecordActivity("auth", "cnki", "CNKI 统一认证等待验证", chErr.Error(), time.Since(start).Milliseconds(), "pending")
				emitDesktopEvent("auth:challenge", pub)
				return ActionResult{OK: false, Message: chErr.Error(), Challenge: pub}
			}
			setAuthPaused(err.Error())
			RecordActivity("auth", "cnki", "CNKI 登录失败", err.Error(), time.Since(start).Milliseconds(), "error")
			return ActionResult{OK: false, Message: "CNKI 登录失败: " + err.Error()}
		}
		_ = c.persistCookies(username, password)
		RecordActivity("auth", "cnki", "CNKI 登录成功", "已获取 LID 与全域凭证", time.Since(start).Milliseconds(), "ok")
		return ActionResult{OK: true, Message: "CNKI 中国知网登录成功"}
	}

	var res ActionResult
	switch service {
	case "wos":
		res = loginWoS(false)
	case "cnki":
		res = loginCNKI()
	default:
		res = loginWoS(true)
		if res.OK {
			cnkiRes := loginCNKI()
			if cnkiRes.Challenge != nil {
				return cnkiRes
			}
			if !cnkiRes.OK {
				return ActionResult{OK: false, Message: "WoS 登录成功，但 " + cnkiRes.Message}
			}
			res = ActionResult{OK: true, Message: "WoS 与 CNKI 均已登录成功"}
		}
	}
	emitDesktopEvent("auth:updated", currentAuthStatus(false))
	emitDesktopEvent("app:status", nil)
	return res
}

func (a *DesktopApp) SendDynamicCode() ActionResult {
	return a.SendDynamicCodeWithPhone("")
}

func (a *DesktopApp) SendDynamicCodeWithPhone(phone string) ActionResult {
	p := getPendingAuth()
	if p == nil || p.Kind != ChallengeDynamic {
		return ActionResult{OK: false, Message: "当前没有待处理的动态码验证步骤"}
	}
	ok, msg, mobile, err := sendDynamicCodeOnPending(p, phone)
	if err != nil {
		return ActionResult{OK: false, Message: err.Error(), Challenge: p.ToPublic()}
	}
	pub := p.ToPublic()
	emitDesktopEvent("auth:challenge", pub)
	return ActionResult{OK: ok, Message: msg, Mobile: mobile, Challenge: pub}
}

func (a *DesktopApp) SubmitDynamicCode(code string) ActionResult {
	return a.completePendingStep(func(p *PendingAuthSession) (*http.Response, string, *goquery.Document, error) {
		return submitDynamicCodeResponse(p, code)
	}, "动态码验证")
}

func (a *DesktopApp) RefreshCaptcha() ActionResult {
	p := getPendingAuth()
	if p == nil || p.Kind != ChallengeCaptcha {
		return ActionResult{OK: false, Message: "当前没有待处理的图形验证码"}
	}
	img, err := p.Client.fetchCaptchaImage(p.PageURL)
	if err != nil {
		return ActionResult{OK: false, Message: "刷新验证码失败: " + err.Error(), Challenge: p.ToPublic()}
	}
	p.CaptchaImage = img
	pub := p.ToPublic()
	emitDesktopEvent("auth:challenge", pub)
	return ActionResult{OK: true, Message: "验证码已刷新", Challenge: pub}
}

func (a *DesktopApp) PickFreePortAndRestartSSE() ActionResult {
	cfg := LoadConfig()
	basePort := getInt(cfg, "port", 5000)
	listenPublic, _ := cfg["listen_public"].(bool)
	host := "127.0.0.1"
	if listenPublic {
		host = "0.0.0.0"
	}
	chosen := 0
	for p := basePort + 1; p < basePort+50; p++ {
		if p > 65535 {
			break
		}
		ln, err := net.Listen("tcp", fmt.Sprintf("%s:%d", host, p))
		if err == nil {
			_ = ln.Close()
			chosen = p
			break
		}
	}
	if chosen == 0 {
		return ActionResult{OK: false, Message: "未找到可用空闲端口，请在服务设置中手动指定"}
	}
	_ = sseManager.Stop()
	cfg["port"] = chosen
	if err := SaveConfig(cfg); err != nil {
		return ActionResult{OK: false, Message: "保存新端口失败: " + err.Error()}
	}
	if err := sseManager.Start(); err != nil {
		return ActionResult{OK: false, Message: "重启 SSE 失败: " + err.Error()}
	}
	time.Sleep(150 * time.Millisecond)
	emitDesktopEvent("app:status", nil)
	return ActionResult{OK: true, Message: fmt.Sprintf("已自动切换至空闲端口 %d 并启动 MCP SSE 服务", chosen)}
}

func (a *DesktopApp) SubmitCaptcha(code string) ActionResult {
	return a.completePendingStep(func(p *PendingAuthSession) (*http.Response, string, *goquery.Document, error) {
		return submitCaptchaResponse(p, code)
	}, "图形验证码验证")
}

func (a *DesktopApp) SubmitDeviceTrust(trust bool) ActionResult {
	label := "仅登录一次"
	if trust {
		label = "设为可信任设备"
	}
	return a.completePendingStep(func(p *PendingAuthSession) (*http.Response, string, *goquery.Document, error) {
		return submitDeviceTrustChoice(p, trust)
	}, label)
}

func (a *DesktopApp) completePendingStep(
	fn func(p *PendingAuthSession) (*http.Response, string, *goquery.Document, error),
	label string,
) ActionResult {
	start := time.Now()
	p := getPendingAuth()
	if p == nil {
		return ActionResult{OK: false, Message: "当前没有待处理的验证会话，请重新点击登录"}
	}

	resp, body, doc, err := fn(p)
	if err != nil {
		var chErr *AuthChallengeError
		if errors.As(err, &chErr) && chErr.Pending != nil {
			// Preserve service & ContinueAll across chained steps (e.g. Captcha -> SMS 2FA).
			chErr.Pending.Service = p.Service
			chErr.Pending.ContinueAll = p.ContinueAll
			chErr.Pending.CnkiClient = p.CnkiClient
			setPendingAuth(chErr.Pending)
			pub := chErr.Pending.ToPublic()
			emitDesktopEvent("auth:challenge", pub)
			return ActionResult{OK: false, Message: chErr.Error(), Challenge: pub}
		}
		RecordActivity("auth", p.Service, label+"失败", err.Error(), time.Since(start).Milliseconds(), "error")
		return ActionResult{OK: false, Message: label + "失败: " + err.Error(), Challenge: p.ToPublic()}
	}

	// Complete target service login
	cfg := LoadConfig()
	username, password := GetCredentials(cfg)

	if p.Service == "cnki" {
		if p.CnkiClient == nil {
			p.CnkiClient = NewCnkiClient()
			p.CnkiClient.session.Jar = p.Client.client.Jar
		}
		if err := p.CnkiClient.finishLoginAfterSSO(resp, doc); err != nil {
			var chErr *AuthChallengeError
			if errors.As(err, &chErr) && chErr.Pending != nil {
				chErr.Pending.Service = "cnki"
				chErr.Pending.CnkiClient = p.CnkiClient
				setPendingAuth(chErr.Pending)
				pub := chErr.Pending.ToPublic()
				emitDesktopEvent("auth:challenge", pub)
				return ActionResult{OK: false, Message: chErr.Error(), Challenge: pub}
			}
			clearPendingAuth()
			return ActionResult{OK: false, Message: "CNKI 登录收尾失败: " + err.Error()}
		}
		_ = p.CnkiClient.persistCookies(username, password)
		clearPendingAuth()
		setAuthPaused("")
		RecordActivity("auth", "cnki", "CNKI 验证成功", "已获取 LID 与全域凭证", time.Since(start).Milliseconds(), "ok")
		emitDesktopEvent("auth:challenge", nil)
		emitDesktopEvent("auth:updated", currentAuthStatus(false))
		emitDesktopEvent("app:status", nil)
		return ActionResult{OK: true, Message: "CNKI 中国知网登录成功"}
	}

	// WoS service completion
	sid, cookies, err := p.Client.finishWosLogin(resp, body, doc)
	if err != nil {
		var chErr *AuthChallengeError
		if errors.As(err, &chErr) && chErr.Pending != nil {
			chErr.Pending.Service = "wos"
			chErr.Pending.ContinueAll = p.ContinueAll
			setPendingAuth(chErr.Pending)
			pub := chErr.Pending.ToPublic()
			emitDesktopEvent("auth:challenge", pub)
			return ActionResult{OK: false, Message: chErr.Error(), Challenge: pub}
		}
		clearPendingAuth()
		RecordActivity("auth", "wos", label+"后未拿到 SID", err.Error(), time.Since(start).Milliseconds(), "error")
		return ActionResult{OK: false, Message: "WoS 登录收尾失败: " + err.Error()}
	}
	persistWosSession(username, password, sid, cookies)
	RecordActivity("auth", "wos", "WoS 验证成功", "SID: "+maskSecret(sid), time.Since(start).Milliseconds(), "ok")

	continueAll := p.ContinueAll
	clearPendingAuth()
	setAuthPaused("")
	emitDesktopEvent("auth:challenge", nil)

	if continueAll {
		// Reuse newly captured CASTGC silently for CNKI!
		c := NewCnkiClient()
		if err := c.login(username, password); err != nil {
			var chErr *AuthChallengeError
			if errors.As(err, &chErr) && chErr.Pending != nil {
				chErr.Pending.Service = "cnki"
				chErr.Pending.ContinueAll = false
				setPendingAuth(chErr.Pending)
				pub := chErr.Pending.ToPublic()
				emitDesktopEvent("auth:challenge", pub)
				return ActionResult{OK: false, Message: "WoS 登录成功！知网仍需验证: " + chErr.Error(), Challenge: pub}
			}
			emitDesktopEvent("auth:updated", currentAuthStatus(false))
			return ActionResult{OK: false, Message: "WoS 登录成功，但 CNKI 登录失败: " + err.Error()}
		}
		_ = c.persistCookies(username, password)
		RecordActivity("auth", "cnki", "CNKI 共享 SSO 自动登录成功", "复用 CASTGC", time.Since(start).Milliseconds(), "ok")
		emitDesktopEvent("auth:updated", currentAuthStatus(false))
		emitDesktopEvent("app:status", nil)
		return ActionResult{OK: true, Message: "WoS 与 CNKI 均已登录成功（共享一次二次认证）"}
	}

	emitDesktopEvent("auth:updated", currentAuthStatus(false))
	emitDesktopEvent("app:status", nil)
	return ActionResult{OK: true, Message: "Web of Science 登录成功"}
}

func (a *DesktopApp) CancelChallenge() ActionResult {
	clearPendingAuth()
	emitDesktopEvent("auth:challenge", nil)
	emitDesktopEvent("auth:updated", currentAuthStatus(false))
	return ActionResult{OK: true, Message: "已取消当前验证步骤"}
}

func (a *DesktopApp) LogoutClearSessions() ActionResult {
	cfg := LoadConfig()
	cfg["wos_sid"] = ""
	cfg["wos_cookies"] = map[string]any{}
	cfg["cnki_cookies"] = map[string]any{}
	cfg["wos_last_auth"] = ""
	cfg["cnki_last_auth"] = ""
	delete(cfg, "uia_cookies")
	_ = SaveConfig(cfg)
	clearSharedSSOCookies()
	clearPendingAuth()
	setAuthPaused("已手动清除会话，请点击重新登录")
	if jar, err := newCookieJar(); err == nil {
		cnkiClient.session.Jar = jar
	}
	RecordActivity("auth", "cas", "清除所有会话凭证", "已退出 WoS 与 CNKI 登录态", 0, "ok")
	emitDesktopEvent("auth:challenge", nil)
	emitDesktopEvent("auth:updated", currentAuthStatus(false))
	return ActionResult{OK: true, Message: "已清除本地 WoS / CNKI Cookie 与 SSO 缓存"}
}

// --- Library / Papers ---

func (a *DesktopApp) ListPapers(subfolder string) ([]SandboxFileInfo, error) {
	return ListSandboxFiles(subfolder)
}

func (a *DesktopApp) ReadPaperPreview(relPath string, startPage, endPage, maxChars int) (any, error) {
	if maxChars <= 0 {
		maxChars = 12000
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return ReadPaper(ctx, relPath, ReadOptions{
		StartPage: startPage,
		EndPage:   endPage,
		Offset:    0,
		MaxChars:  maxChars,
	})
}

func openWithOS(target string) error {
	switch runtime.GOOS {
	case "windows":
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", target).Start()
	case "darwin":
		return exec.Command("open", target).Start()
	default:
		return exec.Command("xdg-open", target).Start()
	}
}

func (a *DesktopApp) OpenPaperFile(relPath string) ActionResult {
	abs, err := resolvePaperPath(relPath)
	if err != nil {
		return ActionResult{OK: false, Message: err.Error()}
	}
	if err := openWithOS(abs); err != nil {
		return ActionResult{OK: false, Message: "打开文件失败: " + err.Error()}
	}
	return ActionResult{OK: true, Message: "已调用系统默认程序打开"}
}

func (a *DesktopApp) OpenDownloadFolder() ActionResult {
	_ = os.MkdirAll(downloadDir, 0755)
	if err := openWithOS(downloadDir); err != nil {
		return ActionResult{OK: false, Message: "打开目录失败: " + err.Error()}
	}
	return ActionResult{OK: true, Message: downloadDir}
}

func (a *DesktopApp) OpenLogFile() ActionResult {
	p := filepath.Join(filepath.Dir(ConfigPath), "debug.log")
	if _, err := os.Stat(p); err != nil {
		return ActionResult{OK: false, Message: "日志文件尚未生成"}
	}
	if err := openWithOS(p); err != nil {
		return ActionResult{OK: false, Message: "打开日志失败: " + err.Error()}
	}
	return ActionResult{OK: true, Message: p}
}

// --- Search & Download UI ---

func (a *DesktopApp) SearchPapers(source, query, searchType string, limit int) ([]SearchPaperItem, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, errors.New("请输入检索关键词")
	}
	if limit <= 0 {
		limit = 10
	}
	if limit > 30 {
		limit = 30
	}
	start := time.Now()
	if source == "wos" {
		sid, cookies, err := ensureWosSession()
		if err != nil {
			var chErr *AuthChallengeError
			if errors.As(err, &chErr) && chErr.Pending != nil {
				emitDesktopEvent("auth:challenge", chErr.Pending.ToPublic())
			}
			RecordActivity("search", "wos", "WoS 检索失败", query, time.Since(start).Milliseconds(), "error")
			return nil, err
		}
		sanitized, err := sanitizeQuery(query)
		if err != nil {
			return nil, err
		}
		reqURL := fmt.Sprintf("https://www.webofscience.com/api/wosnx/core/runQuerySearch?SID=%s", sid)
		payload := map[string]any{
			"product": "ALLDB", "searchMode": "general_semantic", "viewType": "search", "serviceMode": "summary",
			"search": map[string]any{
				"mode": "general_semantic", "database": "ALLDB", "disableEdit": false,
				"query":   []map[string]any{{"rowText": fmt.Sprintf("TS=(%s)", sanitized)}},
				"display": map[string]any{"key": "nlp", "params": map[string]any{"input": sanitized, "query_type": "Single-Term Concept"}},
				"blending": "blended", "count": limit,
			},
			"retrieve": map[string]any{"first": 1, "count": limit, "history": true, "jcr": true, "sort": "relevance", "locale": "en"},
		}
		data, _ := json.Marshal(payload)
		req, _ := http.NewRequest("POST", reqURL, strings.NewReader(string(data)))
		req.Header.Set("User-Agent", userAgent)
		req.Header.Set("Origin", "https://www.webofscience.com")
		req.Header.Set("Referer", "https://www.webofscience.com/wos/alldb/smart-search")
		req.Header.Set("Content-Type", "text/plain;charset=UTF-8")
		req.Header.Set("Accept", "application/x-ndjson, application/json, text/plain, */*")
		for k, v := range cookies {
			req.AddCookie(&http.Cookie{Name: k, Value: v})
		}
		cli := &http.Client{Timeout: 20 * time.Second, Transport: newUTLSTransport()}
		resp, err := cli.Do(req)
		if err != nil {
			RecordActivity("search", "wos", "WoS 检索异常", err.Error(), time.Since(start).Milliseconds(), "error")
			return nil, err
		}
		defer resp.Body.Close()
		var buf strings.Builder
		bufBytes := make([]byte, 0)
		tmp := make([]byte, 32*1024)
		for {
			n, rerr := resp.Body.Read(tmp)
			if n > 0 {
				bufBytes = append(bufBytes, tmp[:n]...)
			}
			if rerr != nil {
				break
			}
		}
		_ = buf
		parsed, err := parseWosResponse(bufBytes)
		if err != nil {
			return nil, err
		}
		var out []SearchPaperItem
		for _, item := range parsed {
			if item["key"] != "records" {
				continue
			}
			pl, ok := item["payload"].(map[string]any)
			if !ok {
				continue
			}
			for _, recI := range pl {
				rec, ok := recI.(map[string]any)
				if !ok {
					continue
				}
				title := ""
				if titles, ok := rec["titles"].(map[string]any); ok {
					if ti, ok := titles["item"].(map[string]any); ok {
						if en, ok := ti["en"].([]any); ok && len(en) > 0 {
							if em, ok := en[0].(map[string]any); ok {
								title, _ = em["title"].(string)
							}
						}
					}
				}
				src := ""
				if titles, ok := rec["titles"].(map[string]any); ok {
					if s, ok := titles["source"].(map[string]any); ok {
						if en, ok := s["en"].([]any); ok && len(en) > 0 {
							if em, ok := en[0].(map[string]any); ok {
								src, _ = em["title"].(string)
							}
						}
					}
				}
				var authors []string
				if names, ok := rec["names"].(map[string]any); ok {
					if au, ok := names["author"].(map[string]any); ok {
						if en, ok := au["en"].([]any); ok {
							for _, aI := range en {
								if am, ok := aI.(map[string]any); ok {
									if ws, _ := am["wos_standard"].(string); ws != "" {
										authors = append(authors, ws)
									}
								}
							}
						}
					}
				}
				year := ""
				if pub, ok := rec["pub_info"].(map[string]any); ok {
					if y, ok := pub["pubyear"].(float64); ok {
						year = fmt.Sprintf("%.0f", y)
					} else if ys, ok := pub["pubyear"].(string); ok {
						year = ys
					}
				}
				doi, _ := rec["doi"].(string)
				wosID, _ := rec["colluid"].(string)
				out = append(out, SearchPaperItem{
					Title:   title,
					Authors: strings.Join(authors, "; "),
					Source:  src,
					Date:    year,
					DOI:     doi,
					WoSID:   wosID,
				})
			}
		}
		RecordActivity("search", "wos", "WoS 检索: "+query, fmt.Sprintf("返回 %d 条", len(out)), time.Since(start).Milliseconds(), "ok")
		return out, nil
	}

	if searchType == "" {
		searchType = "主题"
	}
	res, err := cnkiClient.Search(query, searchType, limit)
	if err != nil {
		var chErr *AuthChallengeError
		if errors.As(err, &chErr) && chErr.Pending != nil {
			emitDesktopEvent("auth:challenge", chErr.Pending.ToPublic())
		}
		RecordActivity("search", "cnki", "CNKI 检索失败", query, time.Since(start).Milliseconds(), "error")
		return nil, err
	}
	out := make([]SearchPaperItem, 0, len(res))
	for _, r := range res {
		out = append(out, SearchPaperItem{
			Title:    r.Title,
			Authors:  r.Authors,
			Source:   r.Source,
			Date:     r.Date,
			DOI:      r.DOI,
			URL:      r.URL,
			Abstract: r.Abstract,
		})
	}
	RecordActivity("search", "cnki", "CNKI 检索: "+query, fmt.Sprintf("返回 %d 条", len(out)), time.Since(start).Milliseconds(), "ok")
	return out, nil
}

func (a *DesktopApp) DownloadPaperUI(source, urlStr, title, doiOrID, subfolder string) ActionResult {
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	if source == "cnki" || isCNKIURL(urlStr) {
		relPath, _, filename, sz, err := cnkiClient.DownloadPaper(ctx, urlStr, subfolder, title)
		if err != nil {
			RecordActivity("download", "cnki", "下载失败: "+title, err.Error(), time.Since(start).Milliseconds(), "error")
			return ActionResult{OK: false, Message: "知网下载失败: " + err.Error()}
		}
		RecordActivity("download", "cnki", "下载 PDF: "+filename, FormatFileSize(sz), time.Since(start).Milliseconds(), "ok")
		emitDesktopEvent("app:status", nil)
		return ActionResult{OK: true, Message: fmt.Sprintf("已保存 %s (%s)", relPath, FormatFileSize(sz))}
	}

	// Open-access / direct PDF fallback via existing MCP handler
	args := map[string]any{
		"extract_text": false,
		"subfolder":    subfolder,
	}
	if strings.TrimSpace(doiOrID) != "" {
		args["doi_or_wosid"] = strings.TrimSpace(doiOrID)
	} else if strings.TrimSpace(urlStr) != "" {
		args["url"] = strings.TrimSpace(urlStr)
	}
	if strings.TrimSpace(title) != "" {
		args["title"] = strings.TrimSpace(title)
	}
	res, err := downloadLiteratureHandler(ctx, makeCallToolRequest(args))
	if err != nil {
		RecordActivity("download", "wos", "下载异常: "+title, err.Error(), time.Since(start).Milliseconds(), "error")
		return ActionResult{OK: false, Message: err.Error()}
	}
	if res.IsError {
		msg := fmt.Sprintf("%v", res.Content)
		RecordActivity("download", "wos", "下载失败: "+title, msg, time.Since(start).Milliseconds(), "error")
		return ActionResult{OK: false, Message: msg}
	}
	RecordActivity("download", "wos", "下载开放 PDF: "+title, doiOrID, time.Since(start).Milliseconds(), "ok")
	emitDesktopEvent("app:status", nil)
	return ActionResult{OK: true, Message: "已下载并保存到下载沙盒"}
}

func (a *DesktopApp) GetLogs(limit int) []LogEntry {
	return GetRecentLogs(limit)
}

func (a *DesktopApp) ClearLogs() {
	ClearRecentLogs()
}

func (a *DesktopApp) GetMCPConfigs() map[string]string {
	_, addr, _ := sseManager.Status()
	if strings.HasPrefix(addr, "0.0.0.0:") {
		addr = "127.0.0.1:" + strings.TrimPrefix(addr, "0.0.0.0:")
	}
	sseURL := "http://" + addr + "/sse"
	exePath, _ := os.Executable()
	exeEscaped := strings.ReplaceAll(exePath, `\`, `\\`)

	stdioCfg := fmt.Sprintf(`{
  "mcpServers": {
    "academic-search": {
      "command": "%s",
      "args": ["--stdio"]
    }
  }
}`, exeEscaped)

	sseCfg := fmt.Sprintf(`{
  "mcpServers": {
    "academic-search": {
      "url": "%s"
    }
  }
}`, sseURL)

	_ = url.QueryEscape // keep url import used if needed
	return map[string]string{
		"sse_url": sseURL,
		"stdio":   stdioCfg,
		"sse":     sseCfg,
	}
}

func runDesktopGUI() {
	app := NewDesktopApp()
	err := wails.Run(&options.App{
		Title:            "WOS & CNKI 学术文献客户端",
		Width:            1280,
		Height:           820,
		MinWidth:         960,
		MinHeight:        640,
		BackgroundColour: &options.RGBA{R: 3, G: 7, B: 18, A: 255}, // Tailwind gray-950
		AssetServer: &assetserver.Options{
			Assets: desktopAssets,
		},
		OnStartup:  app.startup,
		OnShutdown: app.shutdown,
		Bind: []interface{}{
			app,
		},
		Windows: &windows.Options{
			WebviewIsTransparent: false,
			WindowIsTranslucent:  false,
			Theme:                windows.Dark,
		},
	})
	if err != nil {
		log.Fatalf("[Desktop] Wails exited with error: %v\n", err)
	}
}

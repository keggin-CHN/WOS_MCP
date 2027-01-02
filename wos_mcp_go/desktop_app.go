package main

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/windows"
	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

//go:embed all:frontend/dist
var desktopAssets embed.FS

var (
	desktopCtxMu  sync.RWMutex
	desktopCtx    context.Context
	pendingStepMu sync.Mutex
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

	if err := mcpHTTPManager.Start(); err != nil {
		log.Printf("[Desktop] Failed to start multi-protocol server: %v\n", err)
	}
	go backgroundMaintainer()
	log.Printf("[Desktop] %s v%s started.\n", appName, appVersion)
}

func (a *DesktopApp) shutdown(ctx context.Context) {
	setLogEmitter(nil)
	_ = mcpHTTPManager.Stop()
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
	Username         string   `json:"username"`
	Password         string   `json:"password"`
	HasPassword      bool     `json:"has_password"`
	Port             int      `json:"port"`
	ListenPublic     bool     `json:"listen_public"`
	RestrictLocalPDF bool     `json:"restrict_local_pdf"`
	APIToken         string   `json:"api_token"`
	HasAPIToken      bool     `json:"has_api_token"`
	ClearAPIToken    bool     `json:"clear_api_token,omitempty"`
	DownloadPath     string   `json:"download_path"`
	LocalPDFRoots    []string `json:"local_pdf_roots"`
	UnpaywallEmail   string   `json:"unpaywall_email"`
	ConfigPath       string   `json:"config_path"`
	DownloadAbsDir   string   `json:"download_abs_dir"`
	LogFilePath      string   `json:"log_file_path"`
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
	runes := []rune(s)
	if len(runes) <= 8 {
		return "****"
	}
	return string(runes[:4]) + "••••" + string(runes[len(runes)-4:])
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
		defer cli.session.CloseIdleConnections()
		cli.injectCookiesFromMap(cnkiMap)
		req, errReq := http.NewRequest("GET", "https://kns.cnki.net/kns8s/AdvSearch", nil)
		if errReq == nil {
			req.Header.Set("User-Agent", userAgent)
			resp, err := cli.session.Do(req)
			if err == nil {
				resp.Body.Close()
				finalURL := strings.ToLower(resp.Request.URL.String())
				cnkiValid = resp.StatusCode == 200 &&
					strings.Contains(finalURL, "kns.cnki.net") &&
					!strings.Contains(finalURL, "verify/home") &&
					!strings.Contains(finalURL, "login")
			} else {
				cnkiValid = false
			}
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
	running, addr, errMsg := mcpHTTPManager.Status()
	files, _ := ListSandboxFiles("")
	var count int
	var totalBytes int64
	for _, f := range files {
		if !f.IsDir {
			count++
			totalBytes += f.Size
		}
	}
	displayURL := "http://" + displayAddrFromListen(addr) + "/mcp"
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
		Version:       appVersion,
	}
}

func (a *DesktopApp) GetDashboard(rangeKey string) DashboardData {
	return BuildDashboardData(rangeKey)
}

func (a *DesktopApp) GetSettings() SettingsPayload {
	cfg := LoadConfig()
	user, pwd := GetCredentials(cfg)
	listenPublic, _ := cfg["listen_public"].(bool)
	restrictLocalPDF, _ := cfg["restrict_local_pdf"].(bool)
	dp := getStr(cfg, "download_path")
	if dp == "" {
		dp = "download"
	}
	return SettingsPayload{
		Username:         user,
		Password:         "",
		HasPassword:      pwd != "",
		Port:             getInt(cfg, "port", 5000),
		ListenPublic:     listenPublic,
		RestrictLocalPDF: restrictLocalPDF,
		APIToken:         "",
		HasAPIToken:      configuredAPIToken() != "",
		DownloadPath:     dp,
		LocalPDFRoots:    getStringSlice(cfg, "local_pdf_roots"),
		UnpaywallEmail:   getStr(cfg, "unpaywall_email"),
		ConfigPath:       ConfigPath,
		DownloadAbsDir:   getDownloadDir(),
		LogFilePath:      currentLogFilePath(),
	}
}

func (a *DesktopApp) SaveSettings(req SettingsPayload) ActionResult {
	if req.Port < 1 || req.Port > 65535 {
		return ActionResult{OK: false, Message: "端口必须在 1 到 65535 之间"}
	}
	var resolvedDownloadDir string
	if strings.TrimSpace(req.DownloadPath) != "" {
		var err error
		resolvedDownloadDir, err = validateDownloadDirPath(strings.TrimSpace(req.DownloadPath))
		if err != nil {
			return ActionResult{OK: false, Message: "下载目录无效: " + err.Error()}
		}
	}
	credsChanged := false
	err := UpdateConfig(func(cfg Config) error {
		existingUser, existingPwd := GetCredentials(cfg)
		trimmedUser := strings.TrimSpace(req.Username)
		newPwd := req.Password
		if newPwd == "" {
			newPwd = existingPwd
		}
		credsChanged = req.Password != "" || (trimmedUser != "" && trimmedUser != existingUser)
		if credsChanged {
			SetCredentials(cfg, trimmedUser, newPwd)
		}
		cfg["port"] = req.Port
		cfg["listen_public"] = req.ListenPublic
		cfg["restrict_local_pdf"] = req.RestrictLocalPDF
		if req.ClearAPIToken {
			delete(cfg, "api_token")
		} else if tok := strings.TrimSpace(req.APIToken); tok != "" {
			cfg["api_token"] = tok
		}
		if resolvedDownloadDir != "" {
			cfg["download_path"] = strings.TrimSpace(req.DownloadPath)
		}
		if req.LocalPDFRoots != nil {
			clean := []string{}
			for _, r := range req.LocalPDFRoots {
				t := strings.TrimSpace(r)
				if t == "" {
					continue
				}
				if isUNCOrDevicePath(t) || hasWindowsAlternateDataStream(t) {
					return fmt.Errorf("白名单目录不允许使用 UNC 网络路径或 ADS 路径: %s", t)
				}
				clean = append(clean, t)
			}
			cfg["local_pdf_roots"] = clean
		}
		cfg["unpaywall_email"] = strings.TrimSpace(req.UnpaywallEmail)
		return nil
	})
	if err != nil {
		return ActionResult{OK: false, Message: "保存配置失败: " + err.Error()}
	}
	if credsChanged {
		setAuthPaused("")
	}
	if resolvedDownloadDir != "" {
		setDownloadDir(resolvedDownloadDir)
		_ = os.MkdirAll(resolvedDownloadDir, 0755)
	}
	log.Println("[Settings] 配置已更新并保存到 config.json")
	emitDesktopEvent("app:status", nil)
	return ActionResult{OK: true, Message: "设置已保存（如修改了端口或监听地址，请重启服务生效）"}
}

func (a *DesktopApp) ToggleSSEServer(enable bool) ActionResult {
	if enable {
		if err := mcpHTTPManager.Start(); err != nil {
			return ActionResult{OK: false, Message: "启动服务失败: " + err.Error()}
		}
		emitDesktopEvent("app:status", nil)
		return ActionResult{OK: true, Message: "多协议服务已启动（Streamable HTTP / SSE / JSON-RPC / REST）"}
	}
	if err := mcpHTTPManager.Stop(); err != nil {
		return ActionResult{OK: false, Message: "停止服务失败: " + err.Error()}
	}
	emitDesktopEvent("app:status", nil)
	return ActionResult{OK: true, Message: "多协议服务已停止"}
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
		wosSessionLock.Lock()
		defer wosSessionLock.Unlock()
		client := NewWosLoginClient(username, password)
		defer client.client.CloseIdleConnections()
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
		cnkiSessionLock.Lock()
		defer cnkiSessionLock.Unlock()
		c := NewCnkiClient()
		defer c.session.CloseIdleConnections()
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
	p.mu.Lock()
	p.CaptchaImage = img
	p.mu.Unlock()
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
	tryPort := func(p int) bool {
		if p < 1 || p > 65535 {
			return false
		}
		ln, err := net.Listen("tcp", fmt.Sprintf("%s:%d", host, p))
		if err == nil {
			_ = ln.Close()
			chosen = p
			return true
		}
		return false
	}
	for p := basePort + 1; p < basePort+50 && p <= 65535; p++ {
		if tryPort(p) {
			break
		}
	}
	if chosen == 0 {
		for p := 5000; p < 5050; p++ {
			if p != basePort && tryPort(p) {
				break
			}
		}
	}
	if chosen == 0 {
		return ActionResult{OK: false, Message: "未找到可用空闲端口，请在服务设置中手动指定"}
	}
	_ = mcpHTTPManager.Stop()
	if err := UpdateConfig(func(cfg Config) error {
		cfg["port"] = chosen
		return nil
	}); err != nil {
		return ActionResult{OK: false, Message: "保存新端口失败: " + err.Error()}
	}
	if err := mcpHTTPManager.Start(); err != nil {
		return ActionResult{OK: false, Message: "重启服务失败: " + err.Error()}
	}
	time.Sleep(150 * time.Millisecond)
	emitDesktopEvent("app:status", nil)
	return ActionResult{OK: true, Message: fmt.Sprintf("已自动切换至空闲端口 %d 并启动多协议服务", chosen)}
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
	pendingStepMu.Lock()
	defer pendingStepMu.Unlock()
	start := time.Now()
	p := getPendingAuth()
	if p == nil {
		return ActionResult{OK: false, Message: "当前没有待处理的验证会话，请重新点击登录"}
	}

	resp, body, doc, err := fn(p)
	if err != nil {
		var chErr *AuthChallengeError
		if errors.As(err, &chErr) && chErr.Pending != nil {
			// Preserve service, ContinueAll, and masked phone across chained steps.
			chErr.Pending.Service = p.Service
			chErr.Pending.ContinueAll = p.ContinueAll
			chErr.Pending.CnkiClient = p.CnkiClient
			if chErr.Pending.Phone == "" && p.Phone != "" {
				chErr.Pending.Phone = p.Phone
			}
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
		cnkiSessionLock.Lock()
		if p.CnkiClient == nil {
			p.CnkiClient = NewCnkiClient()
			p.CnkiClient.session.Jar = p.Client.client.Jar
		}
		finishErr := p.CnkiClient.finishLoginAfterSSOWithClient(resp, doc, p.Client)
		if finishErr == nil {
			_ = p.CnkiClient.persistCookies(username, password)
		}
		cnkiSessionLock.Unlock()
		if finishErr != nil {
			var chErr *AuthChallengeError
			if errors.As(finishErr, &chErr) && chErr.Pending != nil {
				chErr.Pending.Service = "cnki"
				chErr.Pending.CnkiClient = p.CnkiClient
				setPendingAuth(chErr.Pending)
				pub := chErr.Pending.ToPublic()
				emitDesktopEvent("auth:challenge", pub)
				return ActionResult{OK: false, Message: chErr.Error(), Challenge: pub}
			}
			clearPendingAuth()
			emitDesktopEvent("auth:challenge", nil)
			emitDesktopEvent("auth:updated", currentAuthStatus(false))
			return ActionResult{OK: false, Message: "CNKI 登录收尾失败: " + finishErr.Error()}
		}
		clearPendingAuth()
		setAuthPaused("")
		RecordActivity("auth", "cnki", "CNKI 验证成功", "已获取 LID 与全域凭证", time.Since(start).Milliseconds(), "ok")
		emitDesktopEvent("auth:challenge", nil)
		emitDesktopEvent("auth:updated", currentAuthStatus(false))
		emitDesktopEvent("app:status", nil)
		return ActionResult{OK: true, Message: "CNKI 中国知网登录成功"}
	}

	// WoS service completion
	wosSessionLock.Lock()
	sid, cookies, err := p.Client.finishWosLogin(resp, body, doc)
	if err == nil {
		persistWosSession(username, password, sid, cookies)
	}
	wosSessionLock.Unlock()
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
		emitDesktopEvent("auth:challenge", nil)
		emitDesktopEvent("auth:updated", currentAuthStatus(false))
		RecordActivity("auth", "wos", label+"后未拿到 SID", err.Error(), time.Since(start).Milliseconds(), "error")
		return ActionResult{OK: false, Message: "WoS 登录收尾失败: " + err.Error()}
	}
	RecordActivity("auth", "wos", "WoS 验证成功", "SID: "+maskSecret(sid), time.Since(start).Milliseconds(), "ok")

	continueAll := p.ContinueAll
	clearPendingAuth()
	setAuthPaused("")
	emitDesktopEvent("auth:challenge", nil)

	if continueAll {
		// Reuse newly captured CASTGC silently for CNKI!
		cnkiSessionLock.Lock()
		c := NewCnkiClient()
		cnkiErr := c.login(username, password)
		if cnkiErr == nil {
			_ = c.persistCookies(username, password)
		}
		c.session.CloseIdleConnections()
		cnkiSessionLock.Unlock()
		if cnkiErr != nil {
			var chErr *AuthChallengeError
			if errors.As(cnkiErr, &chErr) && chErr.Pending != nil {
				chErr.Pending.Service = "cnki"
				chErr.Pending.ContinueAll = false
				setPendingAuth(chErr.Pending)
				pub := chErr.Pending.ToPublic()
				emitDesktopEvent("auth:challenge", pub)
				emitDesktopEvent("auth:updated", currentAuthStatus(false))
				emitDesktopEvent("app:status", nil)
				return ActionResult{OK: false, Message: "WoS 登录成功！知网仍需验证: " + chErr.Error(), Challenge: pub}
			}
			emitDesktopEvent("auth:updated", currentAuthStatus(false))
			emitDesktopEvent("app:status", nil)
			return ActionResult{OK: false, Message: "WoS 登录成功，但 CNKI 登录失败: " + cnkiErr.Error()}
		}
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
	wosSessionLock.Lock()
	cnkiSessionLock.Lock()
	_ = UpdateConfig(func(cfg Config) error {
		cfg["wos_sid"] = ""
		cfg["wos_cookies"] = map[string]any{}
		cfg["cnki_cookies"] = map[string]any{}
		cfg["wos_last_auth"] = ""
		cfg["cnki_last_auth"] = ""
		delete(cfg, "uia_cookies")
		delete(cfg, "sso_cookies")
		return nil
	})
	clearSharedSSOCookies()
	clearPendingAuth()
	setAuthPaused("已手动清除会话，请点击重新登录")
	if jar, err := newCookieJar(); err == nil {
		cnkiClient.session.Jar = jar
	}
	cnkiClient.clearAllTurnPageTokens()
	cnkiSessionLock.Unlock()
	wosSessionLock.Unlock()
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
	if maxChars > maxReadChars {
		maxChars = maxReadChars
	}
	if !strings.EqualFold(filepath.Ext(strings.TrimSpace(relPath)), ".pdf") {
		startPage = 0
		endPage = 0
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
	clean := strings.TrimSpace(target)
	if clean == "" || isUNCOrDevicePath(clean) || !filepath.IsAbs(clean) {
		return errors.New("refusing to open non-local or relative path")
	}
	if _, err := os.Stat(clean); err != nil {
		return err
	}
	return openLocalPathWithOS(clean)
}

func (a *DesktopApp) OpenPaperFile(relPath string) ActionResult {
	abs, err := resolvePaperPath(relPath)
	if err != nil {
		return ActionResult{OK: false, Message: err.Error()}
	}
	switch strings.ToLower(filepath.Ext(abs)) {
	case ".pdf", ".txt", ".md", ".json", ".csv", ".bib", ".ris", ".caj":
	default:
		return ActionResult{OK: false, Message: "出于安全限制，仅允许用系统程序打开文档类文件（pdf/txt/md/json/csv/bib/ris/caj）"}
	}
	if err := openWithOS(abs); err != nil {
		return ActionResult{OK: false, Message: "打开文件失败: " + err.Error()}
	}
	return ActionResult{OK: true, Message: "已调用系统默认程序打开"}
}

func (a *DesktopApp) OpenDownloadFolder() ActionResult {
	dir := getDownloadDir()
	_ = os.MkdirAll(dir, 0755)
	if err := openWithOS(dir); err != nil {
		return ActionResult{OK: false, Message: "打开目录失败: " + err.Error()}
	}
	return ActionResult{OK: true, Message: dir}
}

func (a *DesktopApp) OpenLogFile() ActionResult {
	p := currentLogFilePath()
	if _, err := os.Stat(p); err != nil {
		return ActionResult{OK: false, Message: "日志文件尚未生成"}
	}
	if err := openWithOS(p); err != nil {
		return ActionResult{OK: false, Message: "打开日志失败: " + err.Error()}
	}
	return ActionResult{OK: true, Message: p}
}

// --- Search & Download UI ---

type SearchPageResult struct {
	Items      []SearchPaperItem `json:"items"`
	Total      int               `json:"total"`
	Page       int               `json:"page"`
	PageSize   int               `json:"page_size"`
	TotalPages int               `json:"total_pages"`
	HasMore    bool              `json:"has_more"`
}

func (a *DesktopApp) SearchPapers(source, query, searchType string, limit int) ([]SearchPaperItem, error) {
	if limit <= 0 {
		limit = 20
	}
	res, err := a.SearchPapersPage(source, query, searchType, 1, limit)
	if err != nil {
		return nil, err
	}
	return res.Items, nil
}

func (a *DesktopApp) SearchPapersPage(source, query, searchType string, page, pageSize int) (SearchPageResult, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return SearchPageResult{}, errors.New("请输入检索关键词")
	}
	if page <= 0 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = 20
	}
	if pageSize > 100 {
		pageSize = 100
	}
	start := time.Now()
	if source == "wos" {
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		res, err := searchWosPage(ctx, query, page, pageSize)
		if err != nil {
			var chErr *AuthChallengeError
			if errors.As(err, &chErr) && chErr.Pending != nil {
				emitDesktopEvent("auth:challenge", chErr.Pending.ToPublic())
			}
			RecordActivity("search", "wos", "WoS 检索失败", query, time.Since(start).Milliseconds(), "error")
			return SearchPageResult{}, err
		}
		out := make([]SearchPaperItem, 0, len(res.Results))
		for _, r := range res.Results {
			out = append(out, SearchPaperItem{
				Title:   r.Title,
				Authors: r.Authors,
				Source:  r.Source,
				Date:    r.Year,
				DOI:     r.DOI,
				WoSID:   r.WoSID,
			})
		}
		totalPages := 0
		if res.Total > 0 && res.PageSize > 0 {
			totalPages = (res.Total + res.PageSize - 1) / res.PageSize
		}
		RecordActivity("search", "wos", "WoS 检索: "+query, fmt.Sprintf("第 %d 页返回 %d 条（共 %d 条）", res.Page, len(out), res.Total), time.Since(start).Milliseconds(), "ok")
		return SearchPageResult{
			Items:      out,
			Total:      res.Total,
			Page:       res.Page,
			PageSize:   res.PageSize,
			TotalPages: totalPages,
			HasMore:    res.HasMore,
		}, nil
	}

	if searchType == "" {
		searchType = "主题"
	}
	res, err := cnkiClient.SearchPage(query, searchType, page, pageSize)
	if err != nil {
		var chErr *AuthChallengeError
		if errors.As(err, &chErr) && chErr.Pending != nil {
			emitDesktopEvent("auth:challenge", chErr.Pending.ToPublic())
		}
		RecordActivity("search", "cnki", "CNKI 检索失败", query, time.Since(start).Milliseconds(), "error")
		return SearchPageResult{}, err
	}
	out := make([]SearchPaperItem, 0, len(res.Results))
	for _, r := range res.Results {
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
	totalPages := 0
	if res.Total > 0 && res.PageSize > 0 {
		totalPages = (res.Total + res.PageSize - 1) / res.PageSize
	}
	RecordActivity("search", "cnki", "CNKI 检索: "+query, fmt.Sprintf("第 %d 页返回 %d 条（共 %d 条）", res.Page, len(out), res.Total), time.Since(start).Milliseconds(), "ok")
	return SearchPageResult{
		Items:      out,
		Total:      res.Total,
		Page:       res.Page,
		PageSize:   res.PageSize,
		TotalPages: totalPages,
		HasMore:    res.HasMore,
	}, nil
}

func (a *DesktopApp) DownloadPaperUI(source, urlStr, title, doiOrID, subfolder string) ActionResult {
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	if source == "cnki" || isCNKIURL(urlStr) {
		relPath, _, filename, sz, err := cnkiClient.DownloadPaper(ctx, urlStr, subfolder, title)
		if err != nil {
			var chErr *AuthChallengeError
			if errors.As(err, &chErr) && chErr.Pending != nil {
				emitDesktopEvent("auth:challenge", chErr.Pending.ToPublic())
			}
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
		if p := getPendingAuth(); p != nil {
			emitDesktopEvent("auth:challenge", p.ToPublic())
		}
		msg := extractToolResultText(res)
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
	_, addr, _ := mcpHTTPManager.Status()
	return buildAPIDocsPayload(addr).Configs
}

func (a *DesktopApp) GetAPIDocs() APIDocsPayload {
	_, addr, _ := mcpHTTPManager.Status()
	return buildAPIDocsPayload(addr)
}

func runDesktopGUI() {
	app := NewDesktopApp()
	err := wails.Run(&options.App{
		Title:            appName,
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

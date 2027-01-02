package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type WosSearchRecord struct {
	Title   string
	Authors string
	Source  string
	Year    string
	DOI     string
	WoSID   string
}

type WosSearchPage struct {
	Results  []WosSearchRecord
	Total    int
	Page     int
	PageSize int
	HasMore  bool
}

func sortWosRecordKeys(pl map[string]interface{}) []string {
	keys := make([]string, 0, len(pl))
	for k := range pl {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		ni, erri := strconv.Atoi(keys[i])
		nj, errj := strconv.Atoi(keys[j])
		if erri == nil && errj == nil {
			return ni < nj
		}
		return keys[i] < keys[j]
	})
	return keys
}

var wosSessionLock sync.Mutex

func searchWosPage(ctx context.Context, query string, page, pageSize int) (WosSearchPage, error) {
	if page <= 0 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = 10
	}
	if pageSize > 100 {
		pageSize = 100
	}
	sanitized, err := sanitizeQuery(query)
	if err != nil {
		return WosSearchPage{}, err
	}
	first := (page-1)*pageSize + 1
	var body []byte
	for attempt := 0; attempt < 2; attempt++ {
		sid, cookies, err := ensureWosSession()
		if err != nil {
			return WosSearchPage{}, err
		}

		reqURL := fmt.Sprintf("https://www.webofscience.com/api/wosnx/core/runQuerySearch?SID=%s", sid)
		payload := map[string]interface{}{
			"product":     "ALLDB",
			"searchMode":  "general_semantic",
			"viewType":    "search",
			"serviceMode": "summary",
			"search": map[string]interface{}{
				"mode":        "general_semantic",
				"database":    "ALLDB",
				"disableEdit": false,
				"query":       []map[string]interface{}{{"rowText": fmt.Sprintf("TS=(%s)", sanitized)}},
				"display":     map[string]interface{}{"key": "nlp", "params": map[string]interface{}{"input": sanitized, "query_type": "Single-Term Concept"}},
				"blending":    "blended",
				"count":       pageSize,
			},
			"retrieve": map[string]interface{}{
				"first":     first,
				"count":     pageSize,
				"history":   true,
				"jcr":       true,
				"sort":      "relevance",
				"analyzes":  []string{"TP.Value.6"},
				"trueCount": false,
				"locale":    "en",
			},
		}

		data, _ := json.Marshal(payload)
		req, err := http.NewRequestWithContext(ctx, "POST", reqURL, bytes.NewBuffer(data))
		if err != nil {
			return WosSearchPage{}, err
		}
		req.Header.Set("User-Agent", userAgent)
		req.Header.Set("Origin", "https://www.webofscience.com")
		req.Header.Set("Referer", "https://www.webofscience.com/wos/alldb/smart-search")
		req.Header.Set("Content-Type", "text/plain;charset=UTF-8")
		req.Header.Set("Accept", "application/x-ndjson, application/json, text/plain, */*")
		addWosCookies(req, cookies)

		client := &http.Client{Timeout: 20 * time.Second, Transport: newUTLSTransport()}
		resp, err := client.Do(req)
		if err != nil {
			client.CloseIdleConnections()
			return WosSearchPage{}, err
		}
		body, err = io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		resp.Body.Close()
		client.CloseIdleConnections()
		if err != nil {
			return WosSearchPage{}, err
		}

		expired := resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden ||
			strings.Contains(string(body), "Server.sessionExpired")
		if expired {
			log.Printf("[WOS Search] 检测到会话失效 (HTTP %d)，清理 SID 后重试\n", resp.StatusCode)
			invalidateWosSID()
			if attempt == 0 {
				continue
			}
			return WosSearchPage{}, fmt.Errorf("WoS session expired (HTTP %d)", resp.StatusCode)
		}
		if resp.StatusCode != http.StatusOK {
			return WosSearchPage{}, fmt.Errorf("WoS search returned HTTP %d", resp.StatusCode)
		}
		break
	}
	parsedData, err := parseWosResponse(body)
	if err != nil {
		return WosSearchPage{}, fmt.Errorf("failed to parse WOS response")
	}

	var recordsData map[string]interface{}
	var searchInfo map[string]interface{}
	for _, item := range parsedData {
		if key, ok := item["key"].(string); ok {
			if key == "records" {
				if pl, ok := item["payload"].(map[string]interface{}); ok {
					recordsData = pl
				}
			} else if key == "searchInfo" {
				if pl, ok := item["payload"].(map[string]interface{}); ok {
					searchInfo = pl
				}
			}
		}
	}

	totalResults := 0
	if searchInfo != nil {
		if tr, ok := searchInfo["RecordsFound"].(float64); ok {
			totalResults = int(tr)
		}
	}

	out := make([]WosSearchRecord, 0, len(recordsData))
	for _, k := range sortWosRecordKeys(recordsData) {
		rec, ok := recordsData[k].(map[string]interface{})
		if !ok {
			continue
		}
		title := ""
		if titles, ok := rec["titles"].(map[string]interface{}); ok {
			if item, ok := titles["item"].(map[string]interface{}); ok {
				if en, ok := item["en"].([]interface{}); ok && len(en) > 0 {
					if enM, ok := en[0].(map[string]interface{}); ok {
						title, _ = enM["title"].(string)
					}
				}
			}
		}
		var authors []string
		if names, ok := rec["names"].(map[string]interface{}); ok {
			if author, ok := names["author"].(map[string]interface{}); ok {
				if en, ok := author["en"].([]interface{}); ok {
					for _, aI := range en {
						if aM, ok := aI.(map[string]interface{}); ok {
							if wosStd, _ := aM["wos_standard"].(string); wosStd != "" {
								authors = append(authors, wosStd)
							}
						}
					}
				}
			}
		}
		source := ""
		if titles, ok := rec["titles"].(map[string]interface{}); ok {
			if src, ok := titles["source"].(map[string]interface{}); ok {
				if en, ok := src["en"].([]interface{}); ok && len(en) > 0 {
					if enM, ok := en[0].(map[string]interface{}); ok {
						source, _ = enM["title"].(string)
					}
				}
			}
		}
		year := ""
		if pub, ok := rec["pub_info"].(map[string]interface{}); ok {
			if y, ok := pub["pubyear"].(float64); ok {
				year = fmt.Sprintf("%.0f", y)
			} else if yStr, ok := pub["pubyear"].(string); ok {
				year = yStr
			}
		}
		doi, _ := rec["doi"].(string)
		wosID, _ := rec["colluid"].(string)
		out = append(out, WosSearchRecord{
			Title:   title,
			Authors: strings.Join(authors, "; "),
			Source:  source,
			Year:    year,
			DOI:     doi,
			WoSID:   wosID,
		})
	}

	hasMore := false
	if totalResults > 0 {
		hasMore = first-1+len(out) < totalResults
	} else {
		hasMore = len(out) >= pageSize
	}
	return WosSearchPage{
		Results:  out,
		Total:    totalResults,
		Page:     page,
		PageSize: pageSize,
		HasMore:  hasMore,
	}, nil
}

var wosDisallowedSchoolCookies = map[string]bool{
	"casvfy":                   true,
	"CASTGC":                   true,
	"CAS_DEVICE":               true,
	"sudy_doubleLogin":         true,
	"shib_idp_session_ss":      true,
	"shib_idp_persistent_ss":   true,
	"__Host-shib_idp_session":  true,
}

func addWosCookies(req *http.Request, cookies map[string]string) {
	for k, v := range cookies {
		if wosDisallowedSchoolCookies[k] || k == "" || v == "" {
			continue
		}
		req.AddCookie(&http.Cookie{Name: k, Value: v})
	}
}

func ensureWosSession() (string, map[string]string, error) {
	wosSessionLock.Lock()
	defer wosSessionLock.Unlock()

	cfg := LoadConfig()
	sid, _ := cfg["wos_sid"].(string)
	var cookies map[string]string
	if cookieMap, ok := cfg["wos_cookies"].(map[string]interface{}); ok {
		cookies = make(map[string]string)
		for k, v := range cookieMap {
			if vs, ok2 := v.(string); ok2 {
				cookies[k] = vs
			}
		}
	}

	if sid != "" && verifyWosSession(sid, cookies) {
		return sid, cookies, nil
	}

	log.Println("[WOS] Session expired or not found, logging in...")
	username, password := GetCredentials(cfg)
	if username == "" || password == "" {
		err := errors.New("WOS credentials not configured in config.json or env")
		log.Printf("[WOS Error] %v\n", err)
		return "", nil, err
	}

	client := NewWosLoginClient(username, password)
	defer client.client.CloseIdleConnections()
	newSid, newCookies, err := client.Login()
	if err != nil {
		var chErr *AuthChallengeError
		if errors.As(err, &chErr) && chErr.Pending != nil {
			setPendingAuth(chErr.Pending)
		}
		log.Printf("[WOS Error] Login failed: %v\n", err)
		return "", nil, err
	}

	persistWosSession(username, password, newSid, newCookies)
	log.Printf("[WOS] Session successfully refreshed and saved. SID: %s\n", maskSecret(newSid))

	return newSid, newCookies, nil
}

func invalidateWosSID() {
	wosSessionLock.Lock()
	defer wosSessionLock.Unlock()
	_ = UpdateConfig(func(cfg Config) error {
		if getStr(cfg, "wos_sid") == "" {
			return errNoConfigWrite
		}
		cfg["wos_sid"] = ""
		return nil
	})
}

func persistWosSession(username, password, sid string, cookies map[string]string) {
	_ = UpdateConfig(func(cfg Config) error {
		cfg["wos_sid"] = sid
		cfg["wos_cookies"] = cookies
		cfg["wos_last_auth"] = time.Now().Format("2006-01-02 15:04:05")
		if username != "" && password != "" {
			SetCredentials(cfg, username, password)
		}
		return nil
	})
}

func verifyWosSession(sid string, cookies map[string]string) bool {
	url := fmt.Sprintf("https://www.webofscience.com/api/wosnx/core/runQuerySearch?SID=%s", sid)
	payload := map[string]interface{}{
		"product":     "ALLDB",
		"searchMode":  "general_semantic",
		"viewType":    "search",
		"serviceMode": "summary",
		"search": map[string]interface{}{
			"mode":        "general_semantic",
			"database":    "ALLDB",
			"disableEdit": false,
			"query":       []map[string]interface{}{{"rowText": "TS=(test)"}},
			"display":     map[string]interface{}{"key": "nlp", "params": map[string]interface{}{"input": "test", "query_type": "Single-Term Concept"}},
			"count":       1,
		},
		"retrieve": map[string]interface{}{"count": 1, "history": false, "locale": "en"},
	}

	data, _ := json.Marshal(payload)
	req, err := http.NewRequest("POST", url, bytes.NewBuffer(data))
	if err != nil {
		log.Printf("[WOS Verify] 构造请求失败: %v\n", err)
		return false
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Origin", "https://www.webofscience.com")
	req.Header.Set("Referer", "https://www.webofscience.com/wos/alldb/smart-search")
	req.Header.Set("Content-Type", "text/plain;charset=UTF-8")
	req.Header.Set("Accept", "application/x-ndjson, application/json, text/plain, */*")

	addWosCookies(req, cookies)

	client := &http.Client{Timeout: 15 * time.Second, Transport: newUTLSTransport()}
	defer client.CloseIdleConnections()
	resp, err := client.Do(req)
	if err != nil {
		log.Printf("[WOS Verify] 请求失败: %v\n", err)
		return false
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		log.Printf("[WOS Verify] 会话校验返回非 200 状态码: HTTP %d\n", resp.StatusCode)
		return false
	}

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if strings.Contains(string(body), "Server.sessionExpired") {
		log.Println("[WOS Verify] 服务端返回 Server.sessionExpired")
		return false
	}

	parsedData, err := parseWosResponse(body)
	if err != nil || len(parsedData) == 0 {
		log.Printf("[WOS Verify] 响应解析失败或为空 (err=%v, items=%d)\n", err, len(parsedData))
		return false
	}

	for _, item := range parsedData {
		if key, ok := item["key"].(string); ok && key == "records" {
			if pl, ok := item["payload"].(map[string]interface{}); ok && len(pl) > 0 {
				return true
			}
		}
	}
	log.Println("[WOS Verify] 响应中未包含有效 records")
	return false
}

func parseWosResponse(body []byte) ([]map[string]interface{}, error) {
	var parsedData []map[string]interface{}

	lines := strings.Split(string(body), "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var item map[string]interface{}
		if err := json.Unmarshal([]byte(line), &item); err == nil {
			parsedData = append(parsedData, item)
		}
	}

	if len(parsedData) == 0 {
		// try parse as single JSON array/object
		var single interface{}
		if err := json.Unmarshal(body, &single); err == nil {
			if m, ok := single.(map[string]interface{}); ok {
				parsedData = append(parsedData, m)
			} else if a, ok := single.([]interface{}); ok {
				for _, v := range a {
					if m, ok2 := v.(map[string]interface{}); ok2 {
						parsedData = append(parsedData, m)
					}
				}
			}
		}
	}
	if len(parsedData) == 0 && len(bytes.TrimSpace(body)) > 0 {
		return nil, fmt.Errorf("WoS returned non-JSON response (possibly WAF, maintenance, or login page)")
	}
	return parsedData, nil
}

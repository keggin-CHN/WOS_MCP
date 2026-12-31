package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	maxActivityEntries = 500
	maxLogEntries      = 500
)

type ActivityEntry struct {
	ID         string `json:"id"`
	Timestamp  string `json:"timestamp"`
	UnixMS     int64  `json:"unix_ms"`
	Type       string `json:"type"`    // search, download, read, auth, mcp
	Service    string `json:"service"` // wos, cnki, local, cas, sse
	Title      string `json:"title"`
	Detail     string `json:"detail"`
	DurationMS int64  `json:"duration_ms"`
	Status     string `json:"status"` // Active(ok), Pending, Inactive(error)
}

type LogEntry struct {
	ID        int64  `json:"id"`
	Timestamp string `json:"timestamp"`
	Level     string `json:"level"` // INFO, WARN, ERROR
	Message   string `json:"message"`
}

type ChartDatum struct {
	Label string `json:"label"`
	Value int    `json:"value"`
}

type DashboardData struct {
	Range          string          `json:"range"`
	TotalRequests  int             `json:"total_requests"`
	TotalSearches  int             `json:"total_searches"`
	TotalDownloads int             `json:"total_downloads"`
	SuccessRate    float64         `json:"success_rate"`
	BarData        []ChartDatum    `json:"bar_data"`
	LineData       []ChartDatum    `json:"line_data"`
	Peak           int             `json:"peak"`
	Average        int             `json:"average"`
	Low            int             `json:"low"`
	RecentEntries  []ActivityEntry `json:"recent_entries"`
}

var (
	activityMu      sync.Mutex
	activityLoaded  bool
	activityEntries []ActivityEntry

	logRingMu     sync.Mutex
	logRingSeq    int64
	logRingBuffer []LogEntry
	logEmitterMu  sync.RWMutex
	logEmitter    func(LogEntry)
)

func activityFilePath() string {
	return filepath.Join(filepath.Dir(ConfigPath), "activity.json")
}

func loadActivitiesLocked() {
	if activityLoaded {
		return
	}
	activityLoaded = true
	data, err := os.ReadFile(activityFilePath())
	if err != nil {
		return
	}
	_ = json.Unmarshal(data, &activityEntries)
}

func saveActivitiesLocked() {
	data, err := json.MarshalIndent(activityEntries, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(activityFilePath(), data, 0644)
}

func RecordActivity(kind, service, title, detail string, durationMS int64, status string) {
	now := time.Now()
	entry := ActivityEntry{
		ID:         fmt.Sprintf("ACT-%d", now.UnixMilli()%1000000),
		Timestamp:  now.Format("2006-01-02 15:04:05"),
		UnixMS:     now.UnixMilli(),
		Type:       kind,
		Service:    service,
		Title:      title,
		Detail:     detail,
		DurationMS: durationMS,
		Status:     status,
	}

	activityMu.Lock()
	loadActivitiesLocked()
	activityEntries = append([]ActivityEntry{entry}, activityEntries...)
	if len(activityEntries) > maxActivityEntries {
		activityEntries = activityEntries[:maxActivityEntries]
	}
	saveActivitiesLocked()
	activityMu.Unlock()
}

func BuildDashboardData(rangeKey string) DashboardData {
	now := time.Now()
	var cutoff time.Time
	var barLabels []string
	var barStarts []time.Time
	var lineLabels []string
	var lineStarts []time.Time

	switch rangeKey {
	case "7d":
		cutoff = now.AddDate(0, 0, -6).Truncate(24 * time.Hour)
		for i := 0; i < 7; i++ {
			t := cutoff.AddDate(0, 0, i)
			lbl := t.Format("01/02")
			barLabels = append(barLabels, lbl)
			barStarts = append(barStarts, t)
			lineLabels = append(lineLabels, lbl)
			lineStarts = append(lineStarts, t)
		}
	case "90d":
		rangeKey = "90d"
		cutoff = now.AddDate(0, 0, -89).Truncate(24 * time.Hour)
		for i := 0; i < 12; i++ {
			t := cutoff.AddDate(0, 0, i*7)
			barLabels = append(barLabels, t.Format("01/02"))
			barStarts = append(barStarts, t)
		}
		for i := 0; i < 7; i++ {
			t := cutoff.AddDate(0, 0, i*13)
			lineLabels = append(lineLabels, t.Format("01/02"))
			lineStarts = append(lineStarts, t)
		}
	case "1y":
		cutoff = time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location()).AddDate(0, -11, 0)
		for i := 0; i < 12; i++ {
			t := cutoff.AddDate(0, i, 0)
			barLabels = append(barLabels, t.Format("01月"))
			barStarts = append(barStarts, t)
		}
		for i := 0; i < 7; i++ {
			t := cutoff.AddDate(0, i*2, 0)
			if t.After(now) {
				t = now
			}
			lineLabels = append(lineLabels, t.Format("06/01"))
			lineStarts = append(lineStarts, t)
		}
	default:
		rangeKey = "30d"
		cutoff = now.AddDate(0, 0, -29).Truncate(24 * time.Hour)
		for i := 0; i < 10; i++ {
			t := cutoff.AddDate(0, 0, i*3)
			barLabels = append(barLabels, t.Format("01/02"))
			barStarts = append(barStarts, t)
		}
		for i := 0; i < 7; i++ {
			t := cutoff.AddDate(0, 0, i*4)
			lineLabels = append(lineLabels, t.Format("01/02"))
			lineStarts = append(lineStarts, t)
		}
	}

	activityMu.Lock()
	loadActivitiesLocked()
	snapshot := make([]ActivityEntry, len(activityEntries))
	copy(snapshot, activityEntries)
	activityMu.Unlock()

	barCounts := make([]int, len(barLabels))
	lineTotals := make([]int, len(lineLabels))
	lineOK := make([]int, len(lineLabels))

	var total, searches, downloads, okCount int
	recent := make([]ActivityEntry, 0, 50)

	for _, e := range snapshot {
		if len(recent) < 50 {
			recent = append(recent, e)
		}
		t := time.UnixMilli(e.UnixMS)
		if t.Before(cutoff) {
			continue
		}
		total++
		if e.Type == "search" {
			searches++
		}
		if e.Type == "download" {
			downloads++
		}
		if e.Status == "ok" {
			okCount++
		}

		for i := len(barStarts) - 1; i >= 0; i-- {
			if !t.Before(barStarts[i]) {
				barCounts[i]++
				break
			}
		}
		for i := len(lineStarts) - 1; i >= 0; i-- {
			if !t.Before(lineStarts[i]) {
				lineTotals[i]++
				if e.Status == "ok" {
					lineOK[i]++
				}
				break
			}
		}
	}

	barData := make([]ChartDatum, len(barLabels))
	for i, lbl := range barLabels {
		barData[i] = ChartDatum{Label: lbl, Value: barCounts[i]}
	}

	lineData := make([]ChartDatum, len(lineLabels))
	peak, low, sum := 0, 100, 0
	nonEmpty := 0
	for i, lbl := range lineLabels {
		pct := 0
		if lineTotals[i] > 0 {
			pct = (lineOK[i] * 100) / lineTotals[i]
			nonEmpty++
			sum += pct
			if pct > peak {
				peak = pct
			}
			if pct < low {
				low = pct
			}
		}
		lineData[i] = ChartDatum{Label: lbl, Value: pct}
	}
	avg := 0
	if nonEmpty > 0 {
		avg = sum / nonEmpty
	} else {
		low = 0
	}

	rate := 0.0
	if total > 0 {
		rate = float64(okCount*1000/total) / 10.0
	}

	return DashboardData{
		Range:          rangeKey,
		TotalRequests:  total,
		TotalSearches:  searches,
		TotalDownloads: downloads,
		SuccessRate:    rate,
		BarData:        barData,
		LineData:       lineData,
		Peak:           peak,
		Average:        avg,
		Low:            low,
		RecentEntries:  recent,
	}
}

func setLogEmitter(fn func(LogEntry)) {
	logEmitterMu.Lock()
	logEmitter = fn
	logEmitterMu.Unlock()
}

type logRingWriter struct {
	underlying io.Writer
}

func (w *logRingWriter) Write(p []byte) (int, error) {
	if w.underlying != nil {
		_, _ = w.underlying.Write(p)
	}
	text := strings.TrimSpace(string(p))
	if text != "" {
		lines := strings.Split(text, "\n")
		for _, ln := range lines {
			ln = strings.TrimSpace(ln)
			if ln == "" {
				continue
			}
			level := "INFO"
			upper := strings.ToUpper(ln)
			if strings.Contains(upper, "ERROR") || strings.Contains(upper, "FAILED") || strings.Contains(ln, "失败") {
				level = "ERROR"
			} else if strings.Contains(upper, "WARN") || strings.Contains(ln, "需要") || strings.Contains(ln, "captcha") || strings.Contains(ln, "2FA") {
				level = "WARN"
			}
			logRingMu.Lock()
			logRingSeq++
			entry := LogEntry{
				ID:        logRingSeq,
				Timestamp: time.Now().Format("15:04:05"),
				Level:     level,
				Message:   ln,
			}
			logRingBuffer = append(logRingBuffer, entry)
			if len(logRingBuffer) > maxLogEntries {
				logRingBuffer = logRingBuffer[len(logRingBuffer)-maxLogEntries:]
			}
			logRingMu.Unlock()

			logEmitterMu.RLock()
			em := logEmitter
			logEmitterMu.RUnlock()
			if em != nil {
				em(entry)
			}
		}
	}
	return len(p), nil
}

func GetRecentLogs(limit int) []LogEntry {
	logRingMu.Lock()
	defer logRingMu.Unlock()
	if limit <= 0 || limit > len(logRingBuffer) {
		limit = len(logRingBuffer)
	}
	start := len(logRingBuffer) - limit
	out := make([]LogEntry, limit)
	copy(out, logRingBuffer[start:])
	return out
}

func ClearRecentLogs() {
	logRingMu.Lock()
	logRingBuffer = nil
	logRingMu.Unlock()
}

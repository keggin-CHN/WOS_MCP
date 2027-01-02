package main

import (
	"bytes"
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
	Range string `json:"range,omitempty"`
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
	activitySeq     uint64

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
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	_ = json.Unmarshal(data, &activityEntries)
}

func saveActivitiesLocked() {
	data, err := json.MarshalIndent(activityEntries, "", "  ")
	if err != nil {
		return
	}
	_ = writeFileAtomic(activityFilePath(), data, 0600)
}

func RecordActivity(kind, service, title, detail string, durationMS int64, status string) {
	now := time.Now()

	activityMu.Lock()
	activitySeq++
	entry := ActivityEntry{
		ID:         fmt.Sprintf("ACT-%d-%d", now.UnixMilli()%1000000, activitySeq),
		Timestamp:  now.Format("2006-01-02 15:04:05"),
		UnixMS:     now.UnixMilli(),
		Type:       kind,
		Service:    service,
		Title:      title,
		Detail:     detail,
		DurationMS: durationMS,
		Status:     status,
	}
	loadActivitiesLocked()
	activityEntries = append([]ActivityEntry{entry}, activityEntries...)
	if len(activityEntries) > maxActivityEntries {
		activityEntries = activityEntries[:maxActivityEntries]
	}
	saveActivitiesLocked()
	activityMu.Unlock()
}

type chartBucket struct {
	start time.Time
	label string
	rng   string
}

func startOfLocalDay(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
}

// buildEvenDayBuckets partitions [cutoff, cutoff+totalDays) into numBuckets
// contiguous local-day buckets whose labels end on the bucket's inclusive end date
// (so the rightmost bucket always ends on today rather than a stale start date).
func buildEvenDayBuckets(cutoff time.Time, totalDays, numBuckets int) []chartBucket {
	buckets := make([]chartBucket, 0, numBuckets)
	for i := 0; i < numBuckets; i++ {
		startOff := (i * totalDays) / numBuckets
		endOffExcl := ((i + 1) * totalDays) / numBuckets
		if endOffExcl <= startOff {
			endOffExcl = startOff + 1
		}
		start := cutoff.AddDate(0, 0, startOff)
		endIncl := cutoff.AddDate(0, 0, endOffExcl-1)
		lbl := endIncl.Format("01/02")
		rng := lbl
		if !start.Equal(endIncl) {
			rng = start.Format("01/02") + "–" + endIncl.Format("01/02")
		}
		buckets = append(buckets, chartBucket{start: start, label: lbl, rng: rng})
	}
	return buckets
}

func BuildDashboardData(rangeKey string) DashboardData {
	return buildDashboardDataAt(rangeKey, time.Now())
}

func buildDashboardDataAt(rangeKey string, now time.Time) DashboardData {
	today := startOfLocalDay(now)
	var cutoff time.Time
	var barBuckets []chartBucket
	var lineBuckets []chartBucket

	switch rangeKey {
	case "7d":
		cutoff = today.AddDate(0, 0, -6)
		barBuckets = buildEvenDayBuckets(cutoff, 7, 7)
		lineBuckets = buildEvenDayBuckets(cutoff, 7, 7)
	case "90d":
		rangeKey = "90d"
		cutoff = today.AddDate(0, 0, -89)
		barBuckets = buildEvenDayBuckets(cutoff, 90, 12)
		lineBuckets = buildEvenDayBuckets(cutoff, 90, 7)
	case "1y":
		cutoff = time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location()).AddDate(0, -11, 0)
		for i := 0; i < 12; i++ {
			t := cutoff.AddDate(0, i, 0)
			barBuckets = append(barBuckets, chartBucket{
				start: t,
				label: t.Format("01月"),
				rng:   t.Format("2006/01"),
			})
		}
		for i := 0; i < 7; i++ {
			startIdx := (i * 12) / 7
			endIdxExcl := ((i + 1) * 12) / 7
			if endIdxExcl <= startIdx {
				endIdxExcl = startIdx + 1
			}
			start := cutoff.AddDate(0, startIdx, 0)
			endIncl := cutoff.AddDate(0, endIdxExcl-1, 0)
			lbl := endIncl.Format("06/01")
			rng := lbl
			if startIdx != endIdxExcl-1 {
				rng = start.Format("06/01") + "–" + lbl
			}
			lineBuckets = append(lineBuckets, chartBucket{start: start, label: lbl, rng: rng})
		}
	default:
		rangeKey = "30d"
		cutoff = today.AddDate(0, 0, -29)
		barBuckets = buildEvenDayBuckets(cutoff, 30, 30)
		lineBuckets = buildEvenDayBuckets(cutoff, 30, 7)
	}

	activityMu.Lock()
	loadActivitiesLocked()
	snapshot := make([]ActivityEntry, len(activityEntries))
	copy(snapshot, activityEntries)
	activityMu.Unlock()

	barCounts := make([]int, len(barBuckets))
	lineTotals := make([]int, len(lineBuckets))
	lineOK := make([]int, len(lineBuckets))

	var total, searches, downloads, okCount int
	recent := make([]ActivityEntry, 0, 50)

	for _, e := range snapshot {
		if len(recent) < 50 {
			recent = append(recent, e)
		}
		t := time.UnixMilli(e.UnixMS).In(now.Location())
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

		for i := len(barBuckets) - 1; i >= 0; i-- {
			if !t.Before(barBuckets[i].start) {
				barCounts[i]++
				break
			}
		}
		for i := len(lineBuckets) - 1; i >= 0; i-- {
			if !t.Before(lineBuckets[i].start) {
				lineTotals[i]++
				if e.Status == "ok" {
					lineOK[i]++
				}
				break
			}
		}
	}

	barData := make([]ChartDatum, len(barBuckets))
	for i, b := range barBuckets {
		barData[i] = ChartDatum{Label: b.label, Range: b.rng, Value: barCounts[i]}
	}

	lineData := make([]ChartDatum, len(lineBuckets))
	peak, low, sum := 0, 100, 0
	nonEmpty := 0
	for i, b := range lineBuckets {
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
		lineData[i] = ChartDatum{Label: b.label, Range: b.rng, Value: pct}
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

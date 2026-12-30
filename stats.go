package main

import (
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"time"
)

// Hourly visit counters for the last 7 days. No IPs, no cookies.
// Kept in memory; saved to STATS_FILE once a minute and on shutdown when that is set.
const hoursKept = 7 * 24

type Hour struct {
	Views int `json:"views"` // HTML pages served
	S2xx  int `json:"s2xx"`  // responses by status class
	S3xx  int `json:"s3xx"`
	S4xx  int `json:"s4xx"`
	S5xx  int `json:"s5xx"`
}

type HourAt struct {
	Time int64 `json:"time"` // ms since the epoch, start of the hour
	Hour
}

var (
	statsMu sync.Mutex
	buckets = map[int64]*Hour{} // key: hours since the epoch
)

const hourMS = int64(3_600_000)

func nowHour() int64 { return time.Now().UnixMilli() / hourMS }

func pruneStatsLocked() {
	for h := range buckets {
		if h <= nowHour()-hoursKept {
			delete(buckets, h)
		}
	}
}

func bucketLocked() *Hour {
	b := buckets[nowHour()]
	if b == nil {
		pruneStatsLocked()
		b = &Hour{}
		buckets[nowHour()] = b
	}
	return b
}

func countView() {
	statsMu.Lock()
	bucketLocked().Views++
	statsMu.Unlock()
}

func countStatus(code int) {
	statsMu.Lock()
	defer statsMu.Unlock()
	switch code / 100 {
	case 2:
		bucketLocked().S2xx++
	case 3:
		bucketLocked().S3xx++
	case 4:
		bucketLocked().S4xx++
	case 5:
		bucketLocked().S5xx++
	}
}

// history returns the last 7 days, oldest first, including empty hours.
func history() []HourAt {
	statsMu.Lock()
	defer statsMu.Unlock()
	out := make([]HourAt, hoursKept)
	for i := range out {
		h := nowHour() - hoursKept + 1 + int64(i)
		out[i].Time = h * hourMS
		if b := buckets[h]; b != nil {
			out[i].Hour = *b
		}
	}
	return out
}

func saveStats() {
	if cfg.statsFile == "" {
		return
	}
	statsMu.Lock()
	pruneStatsLocked()
	saved := make([][2]any, 0, len(buckets))
	for h, b := range buckets {
		saved = append(saved, [2]any{h, b})
	}
	statsMu.Unlock()
	b, _ := json.Marshal(map[string]any{"hours": saved})
	if err := writeFileAtomic(cfg.statsFile, b, 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "cannot save stats: %v\n", err)
	}
}

func loadStats() {
	if cfg.statsFile == "" {
		return
	}
	if b, err := os.ReadFile(cfg.statsFile); err == nil {
		var saved struct {
			Hours []json.RawMessage `json:"hours"`
		}
		if json.Unmarshal(b, &saved) == nil {
			statsMu.Lock()
			for _, raw := range saved.Hours {
				var pair [2]json.RawMessage
				var h int64
				var b Hour
				if json.Unmarshal(raw, &pair) == nil && json.Unmarshal(pair[0], &h) == nil && json.Unmarshal(pair[1], &b) == nil {
					buckets[h] = &b
				}
			}
			pruneStatsLocked()
			statsMu.Unlock()
		}
	} // missing or unreadable file: start empty
	go func() {
		for range time.Tick(time.Minute) {
			saveStats()
		}
	}()
}

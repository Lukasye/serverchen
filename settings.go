package main

import (
	"encoding/json"
	"math"
	"os"
	"sync"
)

// Settings are edited in the admin UI. Kept in memory; saved to SETTINGS_FILE on every change when that is set.
type Settings struct {
	Throttle struct {
		Enabled   bool `json:"enabled"`
		PerMinute int  `json:"perMinute"` // site requests per client IP per minute
	} `json:"throttle"`
	KeepVersions int `json:"keepVersions"` // old site versions to keep; 0 turns version history off
}

const (
	maxPerMinute = 100_000
	maxKeep      = 100
)

var (
	settingsMu sync.RWMutex
	current    = func() Settings {
		var s Settings
		s.Throttle.PerMinute = 120
		s.KeepVersions = 5
		return s
	}()
)

func getSettings() Settings {
	settingsMu.RLock()
	defer settingsMu.RUnlock()
	return current
}

func intIn(v any, min, max int, what string) (int, error) {
	f, ok := v.(float64)
	if !ok || f != math.Trunc(f) || f < float64(min) || f > float64(max) {
		return 0, herr(400, what+" must be a whole number from "+itoa(min)+" to "+itoa(max))
	}
	return int(f), nil
}

// parseSettings validates a client-supplied object. Missing fields keep their current value.
func parseSettings(in map[string]any) (Settings, error) {
	next := getSettings()
	if v, ok := in["throttle"]; ok && v != nil {
		t, ok := v.(map[string]any)
		if !ok {
			return next, herr(400, "throttle must be an object")
		}
		if e, ok := t["enabled"]; ok {
			b, ok := e.(bool)
			if !ok {
				return next, herr(400, "throttle.enabled must be true or false")
			}
			next.Throttle.Enabled = b
		}
		if p, ok := t["perMinute"]; ok {
			n, err := intIn(p, 1, maxPerMinute, "requests per minute")
			if err != nil {
				return next, err
			}
			next.Throttle.PerMinute = n
		}
	}
	if k, ok := in["keepVersions"]; ok {
		n, err := intIn(k, 0, maxKeep, "versions to keep")
		if err != nil {
			return next, err
		}
		next.KeepVersions = n
	}
	return next, nil
}

func updateSettings(next Settings) error {
	settingsMu.Lock()
	defer settingsMu.Unlock()
	current = next
	if cfg.settingsFile == "" {
		return nil
	}
	b, _ := json.Marshal(current)
	return writeFileAtomic(cfg.settingsFile, b, 0o644)
}

func loadSettings() {
	if cfg.settingsFile == "" {
		return
	}
	b, err := os.ReadFile(cfg.settingsFile)
	if err != nil {
		return // missing file: keep the defaults
	}
	var in map[string]any
	if json.Unmarshal(b, &in) != nil {
		return
	}
	if s, err := parseSettings(in); err == nil {
		settingsMu.Lock()
		current = s
		settingsMu.Unlock()
	}
}

func writeFileAtomic(path string, b []byte, perm os.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, perm); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

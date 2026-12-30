package server

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func readSettings(s *server) (out Settings) {
	s.t.Helper()
	decode(s.t, s.ok("GET", "/api/settings", ""), &out)
	return out
}

func TestSettingsRejectInvalid(t *testing.T) {
	s := newServer(t)
	before := readSettings(s)
	for _, body := range []string{
		`{"throttle":{"perMinute":0}}`, `{"throttle":{"perMinute":1.5}}`, `{"throttle":{"perMinute":100001}}`,
		`{"throttle":{"enabled":"yes"}}`, `{"throttle":7}`,
		`{"keepVersions":-1}`, `{"keepVersions":101}`, `{"keepVersions":"5"}`, `not json`,
	} {
		if r := s.api("PUT", "/api/settings", body); r.status != 400 {
			t.Errorf("%s: status %d, want 400", body, r.status)
		}
	}
	if got := readSettings(s); got != before {
		t.Errorf("settings changed to %+v", got)
	}
}

func TestSettingsSurviveRestart(t *testing.T) {
	file := filepath.Join(t.TempDir(), "settings.json")
	s := newServer(t, "SETTINGS_FILE="+file)
	s.ok("PUT", "/api/settings", `{"throttle":{"perMinute":77}}`)
	s.ok("PUT", "/api/settings", `{"keepVersions":9}`) // the other value is kept
	want := readSettings(s)
	if want.Throttle.PerMinute != 77 || want.KeepVersions != 9 {
		t.Fatalf("settings = %+v", want)
	}
	s.stop()
	s.start()
	if got := readSettings(s); got != want {
		t.Errorf("after restart: %+v, want %+v", got, want)
	}

	s.stop()
	if err := os.WriteFile(file, []byte("{broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	s.start() // a damaged file must not stop the server
	if got := readSettings(s); got != current {
		t.Errorf("with a damaged file: %+v, want the defaults %+v", got, current)
	}
}

func TestThrottle(t *testing.T) {
	s := newServer(t)
	s.write("index.html", "home")
	for range 5 {
		wantStatus(t, s.get("/"), 200) // off by default
	}
	s.ok("PUT", "/api/settings", `{"throttle":{"enabled":true,"perMinute":3}}`)
	for i := range 5 {
		r := s.get("/")
		if i < 3 {
			wantStatus(t, r, 200)
			continue
		}
		wantStatus(t, r, 429)
		if n, _ := strconv.Atoi(r.header.Get("Retry-After")); n < 1 || n > 60 {
			t.Errorf("Retry-After = %q", r.header.Get("Retry-After"))
		}
	}
	s.ok("GET", "/api/files", "") // the admin port is never throttled
	s.ok("PUT", "/api/settings", `{"throttle":{"enabled":false}}`)
	wantStatus(t, s.get("/"), 200)
}

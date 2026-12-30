package server

import (
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

// Every route is documented, with the same rule about who may use it, and nothing else is.
func TestRoutesMatchTheDocs(t *testing.T) {
	doc, err := os.ReadFile("../../docs/api.md")
	if err != nil {
		t.Fatal(err)
	}
	documented := map[string]string{}
	for _, m := range regexp.MustCompile("(?m)^\\| ([A-Z, ]+) \\| `(/api/[^`?\\[]*)[^|]*\\| (.*) \\|$").FindAllStringSubmatch(string(doc), -1) {
		for method := range strings.SplitSeq(m[1], ", ") {
			documented[method+" "+m[2]] = m[3]
		}
	}
	for key, rt := range routes {
		if !strings.Contains(key, " /api/") {
			continue
		}
		text, ok := documented[key]
		if !ok {
			t.Errorf("%s is missing in docs/api.md", key)
		} else if (rt.access == person) != strings.Contains(text, "*Login only.*") {
			t.Errorf("%s: docs/api.md is wrong about *Login only.*", key)
		}
		delete(documented, key)
	}
	for key := range documented {
		t.Errorf("%s is in docs/api.md but does not exist", key)
	}
}

func TestRouteAccess(t *testing.T) {
	s := newServer(t)
	for key, rt := range routes {
		method, path, _ := strings.Cut(key, " ")
		if rt.access != anyone {
			if r := s.do(method, s.admin+path, ""); r.status != 401 {
				t.Errorf("%s without a login: %d", key, r.status)
			}
		}
		if rt.access == person {
			if r := s.api(method, path, ""); r.status != 403 {
				t.Errorf("%s with a token: %d", key, r.status)
			}
		}
	}
	wantStatus(t, s.do("GET", s.admin+"/api/nothing", ""), 401)
	wantStatus(t, s.api("GET", "/api/nothing", ""), 404)
}

func TestAdminPageFiles(t *testing.T) {
	s := newServer(t)
	for _, path := range []string{"/", "/app.js", "/style.css"} {
		r := s.do("GET", s.admin+path, "")
		if r.status != 200 || !strings.Contains(r.header.Get("Content-Security-Policy"), "script-src 'self';") {
			t.Errorf("%s: %d %v", path, r.status, r.header)
		}
		wantStatus(t, s.do("GET", s.admin+path, "", "If-None-Match: "+r.header.Get("Etag")), 304)
	}
}

// A request that is running when the server is told to stop gets its answer.
func TestShutdownFinishesRequests(t *testing.T) {
	s := newServer(t)
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest("PUT", s.admin+"/api/file?path=late.txt", pr)
	req.Header.Set("Authorization", "Bearer "+s.newToken(s.session(firstUser, testPassword)))
	status := make(chan int, 1)
	go func() {
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			status <- 0
			return
		}
		res.Body.Close()
		status <- res.StatusCode
	}()
	pw.WriteString("one ")
	time.Sleep(200 * time.Millisecond)
	stopped := make(chan struct{})
	go func() { s.stop(); close(stopped) }()
	time.Sleep(200 * time.Millisecond)
	pw.WriteString("two")
	pw.Close()
	if got := <-status; got != 200 {
		t.Errorf("status %d, want 200", got)
	}
	<-stopped
	s.wantFile("late.txt", "one two")
}

func TestStatsAreSavedOnlyAfterVisits(t *testing.T) {
	oldCfg, oldBuckets, oldUnsaved := cfg, buckets, unsaved
	t.Cleanup(func() { cfg, buckets, unsaved = oldCfg, oldBuckets, oldUnsaved })
	cfg.statsFile, buckets, unsaved = t.TempDir()+"/stats.json", map[int64]*Hour{}, false
	saveStats()
	if _, err := os.Stat(cfg.statsFile); err == nil {
		t.Error("saved without a visit")
	}
	countView()
	saveStats()
	if _, err := os.Stat(cfg.statsFile); err != nil {
		t.Error(err)
	}
	if unsaved {
		t.Error("still marked as unsaved")
	}
}

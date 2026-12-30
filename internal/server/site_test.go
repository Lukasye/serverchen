package server

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestSiteServesFiles(t *testing.T) {
	s := newServer(t)
	s.write("index.html", "<h1>home</h1>")
	s.write("about/index.html", "about")
	s.write(".well-known/x.txt", "wk")
	s.write("data.unknown", "?")
	s.write("_astro/app.js", "js")
	for path, want := range map[string]struct{ body, ctype, cache string }{
		"/":                  {"<h1>home</h1>", "text/html; charset=utf-8", "no-cache"},
		"/about/":            {"about", "text/html; charset=utf-8", "no-cache"},
		"/.well-known/x.txt": {"wk", "text/plain; charset=utf-8", "no-cache"},
		"/data.unknown":      {"?", "application/octet-stream", "no-cache"},
		"/_astro/app.js":     {"js", "text/javascript; charset=utf-8", "public, max-age=31536000, immutable"},
	} {
		r := s.get(path)
		if r.status != 200 || r.body != want.body || r.header.Get("Content-Type") != want.ctype || r.header.Get("Cache-Control") != want.cache {
			t.Errorf("GET %s = %d %q %v", path, r.status, r.body, r.header)
		}
	}
	wantStatus(t, s.do("POST", s.pub+"/", ""), 405)
}

func TestSiteNotFound(t *testing.T) {
	s := newServer(t)
	if r := s.get("/nope"); r.status != 404 || r.body != "Not found" {
		t.Errorf("default 404 = %d %q", r.status, r.body)
	}
	s.write("404.html", "custom 404")
	if r := s.get("/nope"); r.status != 404 || r.body != "custom 404" {
		t.Errorf("custom 404 = %d %q", r.status, r.body)
	}
}

func TestSiteStaysInside(t *testing.T) {
	s := newServer(t)
	if err := os.Symlink(s.outside, filepath.Join(s.site, "link")); err != nil {
		t.Fatal(err)
	}
	s.write(".sctmp-abc", "partial")
	// Over a raw connection: an HTTP client would clean up the path first.
	for path, want := range map[string]int{
		"/../outside/secret.txt":     403,
		"/%2e%2e/outside/secret.txt": 403,
		"/link/secret.txt":           403,
		"/a%00b":                     400,
		"/.sctmp-abc":                404,
	} {
		c, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", s.sitePort))
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(c, "GET %s HTTP/1.0\r\n\r\n", path)
		res, err := http.ReadResponse(bufio.NewReader(c), nil)
		if err != nil {
			t.Fatal(err)
		}
		if res.StatusCode != want {
			t.Errorf("GET %s: status %d, want %d", path, res.StatusCode, want)
		}
		c.Close()
	}
}

func TestSiteRangesAndHead(t *testing.T) {
	s := newServer(t)
	s.write("range.txt", "0123456789")
	if r := s.get("/range.txt", "Range: bytes=2-4"); r.status != 206 || r.body != "234" {
		t.Errorf("range = %d %q", r.status, r.body)
	}
	r := s.do("HEAD", s.pub+"/range.txt", "")
	if r.status != 200 || r.header.Get("Content-Length") != "10" || r.body != "" {
		t.Errorf("HEAD = %d %q %v", r.status, r.body, r.header)
	}
}

func TestSiteCutsOffStalledClients(t *testing.T) {
	oldCfg, oldTimeout := cfg, stallTimeout
	cfg.siteDir, stallTimeout = t.TempDir(), 500*time.Millisecond
	const size = 64 << 20 // far more than the socket buffers hold
	for _, name := range []string{"big.bin", "404.html"} {
		p := filepath.Join(cfg.siteDir, name)
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(p, size); err != nil {
			t.Fatal(err)
		}
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	// Restore the globals only when no handler can still read them.
	var running sync.WaitGroup
	srv := siteServer()
	h := srv.Handler
	srv.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		running.Add(1)
		defer running.Done()
		h.ServeHTTP(w, r)
	})
	go srv.Serve(l)
	t.Cleanup(func() {
		srv.Close()
		running.Wait()
		cfg, stallTimeout = oldCfg, oldTimeout
	})

	// fetch reads the body in 1 MB steps with a pause before each, after an initial stall.
	fetch := func(path string, stall, pause time.Duration) (n int64) {
		res, err := http.Get("http://" + l.Addr().String() + path)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		time.Sleep(stall)
		for {
			m, err := io.CopyN(io.Discard, res.Body, 1<<20)
			n += m
			if err != nil {
				return n
			}
			time.Sleep(pause)
		}
	}
	for _, path := range []string{"/big.bin", "/missing"} {
		if n := fetch(path, 3*stallTimeout, 0); n >= size {
			t.Errorf("%s: a stalled client still got all %d bytes", path, n)
		}
		// Slow but steady: takes over twice the timeout in total.
		if n := fetch(path, 0, 20*time.Millisecond); n != size {
			t.Errorf("%s: a slow client got %d of %d bytes", path, n, size)
		}
	}
}

func TestSiteConditionalGet(t *testing.T) {
	s := newServer(t)
	s.write("a.txt", "a")
	r := s.get("/a.txt")
	etag, modified := r.header.Get("ETag"), r.header.Get("Last-Modified")
	wantStatus(t, s.get("/a.txt", "If-None-Match: "+etag), 304)
	wantStatus(t, s.get("/a.txt", `If-None-Match: "other"`), 200)
	// Date-only clients: never for a file changed within 2 s, and only on an exact match.
	wantStatus(t, s.get("/a.txt", "If-Modified-Since: "+modified), 200)
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(s.site, "a.txt"), old, old); err != nil {
		t.Fatal(err)
	}
	modified = s.get("/a.txt").header.Get("Last-Modified")
	wantStatus(t, s.get("/a.txt", "If-Modified-Since: "+modified), 304)
	wantStatus(t, s.get("/a.txt", "If-Modified-Since: "+time.Now().UTC().Format(http.TimeFormat)), 200)
}

// visits sums the 7 days of counters, so a test cannot fail at the turn of an hour.
func visits(s *server) (sum Hour) {
	s.t.Helper()
	var h struct{ Hours []HourAt }
	decode(s.t, s.ok("GET", "/api/stats", ""), &h)
	if len(h.Hours) != hoursKept {
		s.t.Errorf("%d hours, want %d", len(h.Hours), hoursKept)
	}
	for _, x := range h.Hours {
		sum.Views += x.Views
		sum.S2xx += x.S2xx
		sum.S3xx += x.S3xx
		sum.S4xx += x.S4xx
		sum.S5xx += x.S5xx
	}
	return sum
}

func TestStatsSurviveRestart(t *testing.T) {
	dir := t.TempDir()
	s := newServer(t, "STATS_FILE="+filepath.Join(dir, "stats.json"))
	s.write("index.html", "home")
	s.write("a.txt", "a")
	s.get("/")
	s.get("/", "If-None-Match: "+s.get("/a.txt").header.Get("ETag"))
	s.get("/a.txt", "If-None-Match: "+s.get("/a.txt").header.Get("ETag"))
	s.get("/missing")
	want := Hour{Views: 2, S2xx: 4, S3xx: 1, S4xx: 1}
	if got := visits(s); got != want {
		t.Errorf("visits = %+v, want %+v", got, want)
	}
	s.stop()
	s.start()
	if got := visits(s); got != want {
		t.Errorf("after restart: visits = %+v, want %+v", got, want)
	}
}

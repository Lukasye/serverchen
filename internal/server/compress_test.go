package server

import (
	"compress/gzip"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSiteCompressesText(t *testing.T) {
	s := newServer(t)
	page := strings.Repeat("<p>hello</p>\n", 500)
	s.write("index.html", page)
	s.write("small.html", "tiny")
	s.write("pic.png", page)
	const accept = "Accept-Encoding: br, gzip"
	unzip := func(r response) string {
		t.Helper()
		zr, err := gzip.NewReader(strings.NewReader(r.body))
		if err != nil {
			t.Fatalf("not gzip: %v", err)
		}
		b, err := io.ReadAll(zr)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	zipped := s.get("/", accept)
	if zipped.header.Get("Content-Encoding") != "gzip" || zipped.header.Get("Vary") != "Accept-Encoding" ||
		zipped.header.Get("Content-Type") != "text/html; charset=utf-8" || unzip(zipped) != page {
		t.Errorf("compressed page: %v, %d bytes", zipped.header, len(zipped.body))
	}
	if n := zipped.header.Get("Content-Length"); n != itoa(len(zipped.body)) || len(zipped.body) > len(page)/10 {
		t.Errorf("Content-Length %s for %d bytes, made from %d", n, len(zipped.body), len(page))
	}
	if r := s.do("HEAD", s.pub+"/", "", accept); r.body != "" || r.header.Get("Content-Length") != zipped.header.Get("Content-Length") {
		t.Errorf("HEAD = %v", r.header)
	}

	plain := s.get("/", "Accept-Encoding: gzip;q=0")
	if plain.body != page || plain.header.Get("Content-Encoding") != "" || plain.header.Get("Vary") != "Accept-Encoding" {
		t.Errorf("plain page: %v", plain.header)
	}
	if plain.header.Get("Etag") == zipped.header.Get("Etag") {
		t.Error("both forms have the same ETag")
	}
	for _, header := range []string{"If-None-Match: " + zipped.header.Get("Etag")} {
		if r := s.get("/", accept, header); r.status != 304 || r.body != "" || r.header.Get("Content-Encoding") != "" {
			t.Errorf("%s: %d %v", header, r.status, r.header)
		}
	}
	if r := s.get("/", accept, "Range: bytes=0-2"); r.status != 206 || r.body != "<p>" {
		t.Errorf("range = %d %q", r.status, r.body)
	}
	for _, path := range []string{"/small.html", "/pic.png"} {
		if r := s.get(path, accept); r.header.Get("Content-Encoding") != "" {
			t.Errorf("%s was compressed", path)
		}
	}

	next := strings.Repeat("<p>other</p>\n", 500)
	s.write("index.html", next)
	if got := unzip(s.get("/", accept)); got != next {
		t.Error("an old version came from the cache")
	}
}

func TestGzipCacheStaysSmall(t *testing.T) {
	c := gzipCache{files: map[string]gzipped{}}
	for i := range 100 {
		c.put(itoa(i), gzipped{"v1", make([]byte, 1<<20)})
		c.put("same", gzipped{itoa(i), nil})
	}
	if c.size > maxGzipCache || len(c.files) < 5 {
		t.Errorf("%d bytes in %d files", c.size, len(c.files))
	}
	if g, ok := c.find("same", "99"); !ok || g.data != nil {
		t.Error("the newest entry is gone")
	}
	if _, ok := c.find("same", "98"); ok {
		t.Error("found an outdated entry")
	}
}

func TestAcceptsGzip(t *testing.T) {
	for header, want := range map[string]bool{
		"": false, "gzip": true, "deflate, GZIP;q=0.5": true, "gzip; q=0": false, "gzip;q=0.000": false, "br": false, "x-gzipped": false,
	} {
		if got := acceptsGzip(&http.Request{Header: http.Header{"Accept-Encoding": {header}}}); got != want {
			t.Errorf("%q: %v", header, got)
		}
	}
}

func TestSiteSymlinks(t *testing.T) {
	s := newServer(t)
	s.write("real/index.html", "inside")
	s.write("real/a.txt", "a")
	for link, target := range map[string]string{
		"relative": "real", "absolute": filepath.Join(s.site, "real"), "loop": "loop", "gone": "nowhere",
		"secret.txt": filepath.Join(s.outside, "secret.txt"),
	} {
		if err := os.Symlink(target, filepath.Join(s.site, link)); err != nil {
			t.Fatal(err)
		}
	}
	for path, want := range map[string]int{
		"/relative/": 200, "/relative/a.txt": 200, "/absolute/": 200, "/absolute/a.txt": 200, "/loop": 404, "/gone": 404, "/secret.txt": 403, "/real/a.txt/x": 404,
	} {
		if r := s.get(path); r.status != want {
			t.Errorf("%s: status %d, want %d", path, r.status, want)
		}
	}
}

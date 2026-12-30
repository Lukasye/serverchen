package server

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPreview(t *testing.T) {
	s := newServer(t, "LOG_REQUESTS=1")
	cookie := s.session(firstUser, testPassword)
	s.write("index.html", `<a href="/">home</a><a href="/blog/">blog</a><a href="//cdn.example/x">cdn</a>`)
	s.write("gone.html", "gone")
	s.write("404.html", `<a href='/'>lost</a>`)
	s.write("pic.png", "0123456789")
	s.edit("blog/index.html", "new post")
	s.edit("style.css", "body { background: url(/pic.png) }")
	s.ok("DELETE", "/api/ai/file?path=gone.html", "")

	wantStatus(t, s.api("POST", "/api/ai/preview", ""), 403) // a token
	var p struct{ URL string }
	decode(t, s.do("POST", s.admin+"/api/ai/preview", "", cookie), &p)
	get := func(path string, status int, want string) {
		t.Helper()
		r := s.do("GET", s.admin+p.URL+path, "") // without the cookie, as in the sandbox
		wantStatus(t, r, status)
		if r.body != want {
			t.Errorf("%s = %q, want %q", path, r.body, want)
		}
	}
	get("", 200, `<a href="`+p.URL+`">home</a><a href="`+p.URL+`blog/">blog</a><a href="//cdn.example/x">cdn</a>`)
	get("blog/", 200, "new post")
	get("blog", 200, "new post")
	get("style.css", 200, "body { background: url("+p.URL+"pic.png) }")
	get("pic.png", 200, "0123456789")
	get("gone.html", 404, `<a href='`+p.URL+`'>lost</a>`)
	get("..%2f..%2fusers.json", 404, `<a href='`+p.URL+`'>lost</a>`)

	outside := filepath.Join(s.root, "secret.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(s.site, "link.txt")); err != nil {
		t.Fatal(err)
	}
	get("link.txt", 404, `<a href='`+p.URL+`'>lost</a>`)

	res, err := http.Get(s.admin + p.URL)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if csp := res.Header.Get("Content-Security-Policy"); !strings.HasPrefix(csp, "sandbox ") || strings.Contains(csp, "same-origin") || strings.Contains(csp, "top-navigation") {
		t.Errorf("Content-Security-Policy = %q", csp)
	}
	if c := res.Header.Get("Cache-Control"); c != "private, no-store" {
		t.Errorf("Cache-Control = %q", c)
	}
	wantStatus(t, s.do("POST", s.admin+p.URL, ""), 405)
	wantStatus(t, s.do("GET", s.admin+"/preview/", ""), 404)
	wantStatus(t, s.do("GET", s.admin+"/preview//", ""), 404)
	wantStatus(t, s.do("GET", s.admin+"/preview/wrong/", ""), 404)

	wantStatus(t, s.do("POST", s.admin+"/api/logout", "", cookie), 200)
	wantStatus(t, s.do("GET", s.admin+p.URL, ""), 404)
}

func TestHidePreviewKey(t *testing.T) {
	for in, want := range map[string]string{"/preview/abc/x/y.css": "/preview/***/x/y.css", "/preview/abc": "/preview/***/", "/api/files": "/api/files"} {
		if got := hidePreviewKey(in); got != want {
			t.Errorf("%s: got %s, want %s", in, got, want)
		}
	}
}

func TestFixLinks(t *testing.T) {
	for in, want := range map[string]string{
		`<img src="/a.png" srcset="/a.png 1x, /b.png 2x, c.png 3x">`: `<img src="/P/a.png" srcset="/P/a.png 1x, /P/b.png 2x, c.png 3x">`,
		`<a href=/x>`:                                         `<a href=/P/x>`,
		`<a href="x/y"> <a href="https://a/b">`:               `<a href="x/y"> <a href="https://a/b">`,
		`@import "/a.css"; url('/b')`:                         `@import "/P/a.css"; url('/P/b')`,
		`import"/a.js";import x from '/b.js';import("/c.js")`: `import"/P/a.js";import x from '/P/b.js';import("/P/c.js")`,
		`1 /2/ 3; a = "/b"`:                                   `1 /2/ 3; a = "/b"`,
	} {
		if got := string(fixLinks([]byte(in), "/P/")); got != want {
			t.Errorf("%s:\n got %s\nwant %s", in, got, want)
		}
	}
}

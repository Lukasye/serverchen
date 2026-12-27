package main

import (
	"archive/tar"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestExtract(t *testing.T) {
	s := newServer(t)
	files := []file{{"mysite/index.html", "hi"}, {"mysite/sub/a.txt", "a"}}
	for kind, archive := range map[string]string{"zip": makeZip(t, files...), "tgz": makeTgz(t, time.Now(), files...)} {
		s.ok("POST", "/api/extract?path="+kind, archive)
		s.wantFile(kind+"/mysite/index.html", "hi")
		s.ok("POST", "/api/extract?path="+kind+"&strip=1", archive)
		s.wantFile(kind+"/index.html", "hi")
		s.wantFile(kind+"/sub/a.txt", "a")
		s.wantMissing(kind + "/mysite") // the second upload replaced the first
	}
}

func TestExtractZipWithFolders(t *testing.T) {
	s := newServer(t)
	s.ok("POST", "/api/extract?path=", makeZip(t, file{"empty/", ""}, file{"a.txt", "a"}))
	if got := s.names(""); !slices.Equal(got, []string{"empty", "a.txt"}) {
		t.Errorf("names = %v", got)
	}
}

// The shape that "tar -czf site.tgz ." and "tar -czf site.tgz mysite" produce.
func TestExtractTarWithFolders(t *testing.T) {
	s := newServer(t)
	dir := func(name string) tar.Header { return tar.Header{Name: name, Typeflag: tar.TypeDir, Mode: 0o755} }
	a := tar.Header{Name: "./sub/a.txt", Typeflag: tar.TypeReg, Mode: 0o644, Size: 1}
	s.ok("POST", "/api/extract?path=", makeTar(t, []tar.Header{dir("./"), dir("./empty/"), dir("./sub/"), a}, []string{"", "", "", "a"}))
	if got := s.names(""); !slices.Equal(got, []string{"empty", "sub"}) {
		t.Errorf("names = %v", got)
	}
	s.wantFile("sub/a.txt", "a")
}

func TestExtractSkipsMacMetadata(t *testing.T) {
	s := newServer(t)
	s.ok("POST", "/api/extract?path=", makeZip(t, file{"a.txt", "a"}, file{"__MACOSX/._a.txt", "x"}, file{"._b", "x"}))
	if got := s.names(""); !slices.Equal(got, []string{"a.txt"}) {
		t.Errorf("names = %v", got)
	}
}

func TestExtractSkipsLinks(t *testing.T) {
	s := newServer(t)
	s.ok("POST", "/api/extract?path=", makeTar(t, []tar.Header{
		{Name: "sym", Typeflag: tar.TypeSymlink, Linkname: "../outside"},
		{Name: "hard", Typeflag: tar.TypeLink, Linkname: "../outside/secret.txt"},
		{Name: "a.txt", Typeflag: tar.TypeReg, Mode: 0o644, Size: 1},
	}, []string{"", "", "a"}))
	if got := s.names(""); !slices.Equal(got, []string{"a.txt"}) {
		t.Errorf("names = %v", got)
	}
}

// Every failed upload must leave the old content as it was, and nothing else.
func TestExtractFailureKeepsOldContent(t *testing.T) {
	s := newServer(t)
	s.write("keep/old.txt", "old")
	big := file{"big.txt", strings.Repeat("a", 2<<20)} // over MAX_EXTRACT_MB=1
	good := makeTgz(t, time.Now(), file{"a.txt", strings.Repeat("abc", 1000)})
	escape := file{"../../escape.txt", "pwn"}
	for _, c := range []struct {
		name, body string
		want       int
	}{
		{"junk", "not an archive", 422},
		{"empty", "", 422},
		{"damaged zip", "PK\x03\x04 broken", 422},
		{"damaged gzip", "\x1f\x8b broken", 422},
		{"cut tgz", good[:len(good)/2], 422},
		{"zip bomb", makeZip(t, big), 413},
		{"tgz bomb", makeTgz(t, time.Now(), big), 413},
		{"zip traversal", makeZip(t, escape), 422},
		{"tgz traversal", makeTgz(t, time.Now(), escape), 422},
		{"absolute path", makeTgz(t, time.Now(), file{"/escape.txt", "pwn"}), 422},
	} {
		t.Run(c.name, func(t *testing.T) {
			wantStatus(t, s.api("POST", "/api/extract?path=keep", c.body), c.want)
			s.wantFile("keep/old.txt", "old")
			if es, _ := os.ReadDir(filepath.Join(s.site, "keep")); len(es) != 1 {
				t.Errorf("left behind: %v", es)
			}
		})
	}
	s.wantMissing("escape.txt")
	s.wantMissing("../escape.txt")
	wantStatus(t, s.api("POST", "/api/extract?path=new", "junk"), 422)
}

func TestExtractChecksSize(t *testing.T) {
	s := newServer(t)
	r := s.api("POST", "/api/extract?path=&name=cut.zip&size=99999", makeZip(t, file{"cut.txt", "x"}))
	wantStatus(t, r, 400)
	if !strings.Contains(r.body, "upload incomplete: received ") {
		t.Errorf("body = %s", r.body)
	}
	s.wantMissing("cut.txt")
}

func TestArchiveName(t *testing.T) {
	for _, c := range []struct {
		raw     string
		strip   int
		trusted bool
		name    string
		ok, bad bool
	}{
		{raw: "a/b.txt", name: "a/b.txt", ok: true},
		{raw: "./a//b.txt", name: "a/b.txt", ok: true},
		{raw: "a/../b.txt", name: "b.txt", ok: true},
		{raw: "a/b.txt", strip: 1, name: "b.txt", ok: true},
		{raw: "a/", strip: 1},
		{raw: "./"},
		{raw: "__MACOSX/a"},
		{raw: "a/._b"},
		{raw: "a/._b", trusted: true, name: "a/._b", ok: true},
		{raw: "/etc/passwd", bad: true},
		{raw: "..", bad: true},
		{raw: "a/../../b", bad: true},
	} {
		name, ok, err := archiveName(c.raw, c.strip, c.trusted)
		if name != c.name || ok != c.ok || (err != nil) != c.bad {
			t.Errorf("archiveName(%q, %d, %v) = %q, %v, %v", c.raw, c.strip, c.trusted, name, ok, err)
		}
	}
}

func TestCleanName(t *testing.T) {
	for in, want := range map[string]string{
		"site.zip":               "site.zip",
		"/evil/dir\\my site.zip": "my site.zip",
		"a\nb\x7f.zip":           "ab.zip",
		"":                       "",
		"/":                      "",
		strings.Repeat("é", 300): strings.Repeat("é", 200),
	} {
		if got := cleanName(in); got != want {
			t.Errorf("cleanName(%q) = %q, want %q", in, got, want)
		}
	}
}

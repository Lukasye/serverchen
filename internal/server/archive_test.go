package server

import (
	"archive/tar"
	"errors"
	"fmt"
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
		{"tgz bomb in a skipped entry", makeTgz(t, time.Now(), file{"__MACOSX/big.txt", big.content}, file{"a.txt", "a"}), 413},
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

func TestExtractLimitsItemsAndHeaders(t *testing.T) {
	oldCfg, oldMax := cfg, maxItems
	t.Cleanup(func() { cfg, maxItems = oldCfg, oldMax })
	cfg.maxExtract, maxItems = 1<<20, 10

	many := func(n int, format string) (out []file) {
		for i := range n {
			out = append(out, file{fmt.Sprintf(format, i), ""})
		}
		return out
	}
	// PAX records are unpacked while looking for the next entry, so no entry's size shows them.
	var headers []tar.Header
	for i := range 3 {
		headers = append(headers, tar.Header{Name: fmt.Sprint(i), Typeflag: tar.TypeReg, Mode: 0o644,
			PAXRecords: map[string]string{"TEST.pad": strings.Repeat("a", 900<<10)}})
	}
	for _, c := range []struct {
		name, tgz, zip string
		want           int // 0 = success
	}{
		{"at the limit", makeTgz(t, time.Now(), many(10, "%d")...), makeZip(t, many(10, "%d")...), 0},
		{"empty files", makeTgz(t, time.Now(), many(11, "%d")...), makeZip(t, many(11, "%d")...), 413},
		{"folders", "", makeZip(t, many(11, "%d/")...), 413},
		{"nested folders", makeTgz(t, time.Now(), file{"a/b/c/d/e/f/g/h/i/j/k", ""}), makeZip(t, file{"a/b/c/d/e/f/g/h/i/j/k/", ""}), 413},
		{"shared folders count once", makeTgz(t, time.Now(), many(8, "a/b/%d")...), makeZip(t, many(8, "a/b/%d")...), 0},
		{"huge headers", makeTar(t, headers, []string{"", "", ""}), "", 413},
	} {
		for kind, data := range map[string]string{"tgz": c.tgz, "zip": c.zip} {
			if data == "" {
				continue
			}
			t.Run(c.name+" "+kind, func(t *testing.T) {
				archive := filepath.Join(t.TempDir(), "archive")
				if err := os.WriteFile(archive, []byte(data), 0o644); err != nil {
					t.Fatal(err)
				}
				var err error
				if kind == "tgz" {
					err = extractTar(archive, t.TempDir(), 0, false)
				} else {
					err = extractZip(archive, t.TempDir(), 0)
				}
				got := 0
				var he *httpError
				if errors.As(err, &he) {
					got = he.status
				} else if err != nil {
					t.Fatal(err)
				}
				if got != c.want {
					t.Errorf("status %d (%v), want %d", got, err, c.want)
				}
				if kind == "tgz" { // our own snapshots have no caps
					if err := extractTar(archive, t.TempDir(), 0, true); err != nil {
						t.Errorf("trusted: %v", err)
					}
				}
			})
		}
	}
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

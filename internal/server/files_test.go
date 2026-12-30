package server

import (
	"archive/zip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestWriteListDownloadDelete(t *testing.T) {
	s := newServer(t)
	s.ok("PUT", "/api/file?path=docs/a.txt", "hello")
	var l struct{ Entries []Entry }
	decode(t, s.ok("GET", "/api/files?path=docs", ""), &l)
	if len(l.Entries) != 1 || l.Entries[0].Name != "a.txt" || l.Entries[0].Type != "file" || l.Entries[0].Size != 5 {
		t.Errorf("entries = %+v", l.Entries) // also proves that no temp file is left or listed
	}
	r := s.ok("GET", "/api/file?path=docs/a.txt", "")
	if r.body != "hello" || !strings.HasPrefix(r.header.Get("Content-Disposition"), "attachment;") {
		t.Errorf("download = %q, %v", r.body, r.header)
	}
	s.ok("PUT", "/api/file?path=docs/a.txt", "v2") // overwrite
	s.wantFile("docs/a.txt", "v2")
	s.ok("DELETE", "/api/file?path=docs", "")
	s.wantMissing("docs")
}

func TestListOrder(t *testing.T) {
	s := newServer(t)
	for _, f := range []string{"b.txt", "A.txt", "z/x", "c.txt", ".sctmp-hidden"} {
		s.write(f, "")
	}
	if got, want := s.names(""), []string{"z", "A.txt", "b.txt", "c.txt"}; !slices.Equal(got, want) {
		t.Errorf("names = %v, want %v", got, want)
	}
}

func TestFileErrors(t *testing.T) {
	s := newServer(t, "MAX_UPLOAD_MB=0.001")
	s.write("dir/a.txt", "a")
	for _, c := range []struct {
		method, path, body string
		want               int
	}{
		{"GET", "/api/files?path=nope", "", 404},
		{"GET", "/api/files?path=dir/a.txt", "", 404},
		{"GET", "/api/file?path=dir", "", 404},
		{"GET", "/api/file?path=nope", "", 404},
		{"PUT", "/api/file?path=dir", "x", 409},
		{"PUT", "/api/file", "x", 400},
		{"PUT", "/api/file?path=big.txt", strings.Repeat("x", 2000), 413},
		{"POST", "/api/extract?path=big", strings.Repeat("x", 2000), 413},
		{"DELETE", "/api/file?path=nope", "", 404},
		{"DELETE", "/api/file", "", 400},
		{"POST", "/api/mkdir", "", 400},
		{"GET", "/api/nope", "", 404},
	} {
		if r := s.api(c.method, c.path, c.body); r.status != c.want {
			t.Errorf("%s %s: status %d, want %d", c.method, c.path, r.status, c.want)
		}
	}
	if got := s.names(""); !slices.Equal(got, []string{"dir"}) {
		t.Errorf("left behind: %v", got)
	}
}

func TestZipDownload(t *testing.T) {
	s := newServer(t)
	s.write("zdir/a.txt", "aaa")
	s.write("zdir/sub/b.png", "bbb")
	s.write("zdir/.sctmp-x", "partial")
	if err := os.Symlink(s.outside, filepath.Join(s.site, "zdir/evil")); err != nil {
		t.Fatal(err)
	}
	r := s.ok("GET", "/api/zip?path=zdir&id=test", "")
	if ct := r.header.Get("Content-Type"); ct != "application/zip" {
		t.Errorf("content type %q", ct)
	}
	zr, err := zip.NewReader(strings.NewReader(r.body), int64(len(r.body)))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range zr.File {
		names = append(names, f.Name)
	}
	if want := []string{"a.txt", "sub/b.png"}; !slices.Equal(names, want) { // no symlink, no temp file
		t.Errorf("zip has %v, want %v", names, want)
	}
	if r := s.ok("GET", "/api/zip-progress?id=none", ""); r.body != `{"done":0,"total":0}` {
		t.Errorf("progress = %s", r.body)
	}
	wantStatus(t, s.api("GET", "/api/zip?path=nope", ""), 404)
}

func TestPathsStayInside(t *testing.T) {
	s := newServer(t)
	for name, target := range map[string]string{"link": s.outside, "dangling": filepath.Join(s.root, "new")} {
		if err := os.Symlink(target, filepath.Join(s.site, name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct{ method, path string }{
		{"GET", "/api/files?path=../.."},
		{"GET", "/api/file?path=../outside/secret.txt"},
		{"GET", "/api/file?path=link/secret.txt"},
		{"GET", "/api/zip?path=link"},
		{"GET", "/api/files?path=a%00b"},
		{"PUT", "/api/file?path=../x"},
		{"PUT", "/api/file?path=link/pwn.txt"},
		{"PUT", "/api/file?path=dangling"},
		{"POST", "/api/mkdir?path=../x"},
		{"POST", "/api/extract?path=../x"},
		{"DELETE", "/api/file?path=../outside"},
		{"DELETE", "/api/file?path=."}, // the root itself
	} {
		if r := s.api(c.method, c.path, "x"); r.status != 400 {
			t.Errorf("%s %s: status %d, want 400", c.method, c.path, r.status)
		}
	}
	s.wantFile("../outside/secret.txt", "secret")
	for _, f := range []string{"../outside/pwn.txt", "../x", "../new"} {
		s.wantMissing(f)
	}
}

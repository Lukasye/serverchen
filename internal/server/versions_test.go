package server

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func upload(s *server, files ...file) {
	s.t.Helper()
	s.ok("POST", "/api/extract?path=", makeZip(s.t, files...))
}

func TestVersionsKeepAndRestore(t *testing.T) {
	s := newServer(t)
	s.ok("PUT", "/api/settings", `{"keepVersions":2}`)
	for _, v := range []string{"one", "two", "three"} {
		upload(s, file{"v.txt", v})
	}
	upload(s, file{"v.txt", "four"}, file{"extra.txt", "x"})
	vs := s.versions()
	if len(vs) != 2 || vs[0].Reason != "upload" || vs[1].Reason != "upload" {
		t.Fatalf("versions = %+v, want the newest 2", vs)
	}

	s.ok("POST", "/api/versions/restore?id="+vs[0].ID, "")
	s.wantFile("v.txt", "three")
	s.wantMissing("extra.txt")
	vs = s.versions()
	if len(vs) != 2 || vs[0].Reason != "restore" {
		t.Fatalf("versions after restore = %+v", vs)
	}
	s.ok("POST", "/api/versions/restore?id="+vs[0].ID, "") // undo the restore
	s.wantFile("v.txt", "four")
	s.wantFile("extra.txt", "x")

	// The swapped-out content is deleted in the background; nothing hidden may stay.
	for i := 0; ; i++ {
		es, err := os.ReadDir(s.site)
		if err != nil {
			t.Fatal(err)
		}
		if len(es) == 2 {
			break
		}
		if i > 100 {
			t.Fatalf("left behind: %v", es)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestVersionsKeepFoldersNotLinks(t *testing.T) {
	s := newServer(t)
	s.write("sub/a.txt", "a")
	if err := os.Mkdir(filepath.Join(s.site, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(s.outside, filepath.Join(s.site, "link")); err != nil {
		t.Fatal(err)
	}
	upload(s, file{"b.txt", "b"})
	s.ok("POST", "/api/versions/restore?id="+s.versions()[0].ID, "")
	if got := s.names(""); !slices.Equal(got, []string{"empty", "sub"}) {
		t.Errorf("names = %v", got)
	}
	s.wantFile("sub/a.txt", "a")
	s.wantFile("../outside/secret.txt", "secret")
}

func TestVersionsLowerLimit(t *testing.T) {
	s := newServer(t)
	for _, v := range []string{"one", "two", "three", "four"} {
		upload(s, file{"v.txt", v})
	}
	for _, c := range []struct {
		body string
		want int
	}{{`{"keepVersions":1}`, 1}, {`{"keepVersions":0}`, 0}} {
		s.ok("PUT", "/api/settings", c.body)
		if n := len(s.versions()); n != c.want {
			t.Errorf("%s: %d versions, want %d", c.body, n, c.want)
		}
	}
	upload(s, file{"v.txt", "five"})
	s.wantFile("v.txt", "five")
	if n := len(s.versions()); n != 0 {
		t.Errorf("%d versions saved while off", n)
	}
}

// A browser that cached one version must see the other one after an upload or a restore, even when
// both archives carry the same file dates (reproducible builds).
func TestVersionsAreNeverStale(t *testing.T) {
	s := newServer(t)
	page := func(v string) string { return makeTgz(t, time.Unix(0, 0), file{"page.html", v}) }
	cached := func(r response) []string {
		return []string{"If-Modified-Since: " + r.header.Get("Last-Modified"), "If-None-Match: " + r.header.Get("ETag")}
	}
	want := func(r response, body string) {
		t.Helper()
		if r.status != 200 || r.body != body {
			t.Errorf("got %d %q, want 200 %q", r.status, r.body, body)
		}
	}
	s.ok("POST", "/api/extract?path=", page("version A"))
	a := s.get("/page.html")
	want(a, "version A")
	s.ok("POST", "/api/extract?path=", page("version B"))
	b := s.get("/page.html", cached(a)...)
	want(b, "version B")
	s.ok("POST", "/api/versions/restore?id="+s.versions()[0].ID, "")
	want(s.get("/page.html", cached(a)[0]), "version A") // date only
	want(s.get("/page.html", cached(b)...), "version A")
}

func TestVersionNotes(t *testing.T) {
	s := newServer(t)
	upload(s, file{"n.txt", "before"})
	archive := makeZip(t, file{"n.txt", "after"}, file{"m.txt", "more"})
	s.ok("POST", "/api/extract?path=&name=%2Fevil%2Fdir%5Cmy%20site.zip", archive)
	v := s.versions()[0]
	if v.File != "my site.zip" || v.User != "admin" || v.ArchiveSize != int64(len(archive)) || v.SiteBytes != 6 || v.Files != 1 || v.Size == 0 {
		t.Errorf("version = %+v", v)
	}
}

func TestVersionsUnchangedByFailedUpload(t *testing.T) {
	s := newServer(t)
	upload(s, file{"a.txt", "a"})
	upload(s, file{"a.txt", "b"})
	before := s.versions()
	wantStatus(t, s.api("POST", "/api/extract?path=", "not an archive"), 422)
	wantStatus(t, s.api("POST", "/api/extract?path=&size=1", makeZip(t, file{"a.txt", "c"})), 400)
	if got := s.versions(); !reflect.DeepEqual(got, before) {
		t.Errorf("versions = %+v, want %+v", got, before)
	}
}

func TestRestoreErrors(t *testing.T) {
	s := newServer(t)
	wantStatus(t, s.api("POST", "/api/versions/restore?id=../../etc/passwd", ""), 400)
	wantStatus(t, s.api("POST", "/api/versions/restore?id=", ""), 400)
	wantStatus(t, s.api("POST", "/api/versions/restore?id=1234567890123-upload", ""), 404)
}

func TestVersionsNotConfigured(t *testing.T) {
	s := newServer(t, "VERSIONS_DIR=")
	upload(s, file{"a.txt", "a"})
	upload(s, file{"a.txt", "b"})
	if n := len(s.versions()); n != 0 {
		t.Errorf("%d versions", n)
	}
	if r := s.ok("GET", "/api/settings", ""); !strings.Contains(r.body, `"versionsAvailable":false`) {
		t.Errorf("settings = %s", r.body)
	}
	wantStatus(t, s.api("POST", "/api/versions/restore?id=1234567890123-upload", ""), 409)
}

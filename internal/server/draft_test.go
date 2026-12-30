package server

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type draftState struct {
	Available, CanUndo bool
	Rev                string
	Changes            []PendingChange
}

func (s *server) draft() draftState {
	s.t.Helper()
	var d draftState
	decode(s.t, s.ok("GET", "/api/ai", ""), &d)
	return d
}

// summary lists the pending changes as "action path", with a "!" for a conflict.
func (d draftState) summary() string {
	var out []string
	for _, c := range d.Changes {
		x := c.Action + " " + c.Path
		if c.Conflict {
			x += "!"
		}
		out = append(out, x)
	}
	return strings.Join(out, ", ")
}

func (s *server) wantDraft(want string) {
	s.t.Helper()
	if got := s.draft().summary(); got != want {
		s.t.Errorf("draft = %q, want %q", got, want)
	}
}

func (s *server) edit(path, content string) {
	s.t.Helper()
	s.ok("PUT", "/api/ai/file?path="+url.QueryEscape(path), content)
}

func (s *server) accept(rev string) response {
	s.t.Helper()
	return s.do("POST", s.admin+"/api/ai/accept?rev="+rev, "", s.session(firstUser, testPassword))
}

func TestDraftAcceptAndUndo(t *testing.T) {
	s := newServer(t)
	s.write("index.html", "old\n")
	s.write("gone.txt", "gone")
	s.write("same.txt", "same")
	if err := os.Chmod(filepath.Join(s.site, "index.html"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.edit("index.html", "new\n")
	s.edit("./blog/../blog/post.html", "post")
	s.ok("DELETE", "/api/ai/file?path=gone.txt", "")
	s.wantDraft("create blog/post.html, delete gone.txt, edit index.html")

	// The draft shows the result, the site stays as it is.
	for path, want := range map[string]string{"index.html": "new\n", "blog/post.html": "post", "same.txt": "same"} {
		if r := s.ok("GET", "/api/ai/file?path="+path, ""); r.body != want {
			t.Errorf("draft of %s = %q, want %q", path, r.body, want)
		}
	}
	wantStatus(t, s.api("GET", "/api/ai/file?path=gone.txt", ""), 404)
	s.wantFile("index.html", "old\n")
	s.wantFile("gone.txt", "gone")
	s.wantMissing("blog")
	if r := s.ok("GET", "/api/ai/diff?path=index.html", ""); r.body != `{"hunks":[{"oldStart":1,"newStart":1,"lines":[{"op":"-","text":"old"},{"op":"+","text":"new"}]}],"text":true}` {
		t.Errorf("diff = %s", r.body)
	}

	s.stop() // the draft survives a restart
	s.start()
	wantStatus(t, s.accept(s.draft().Rev), 200)
	s.wantFile("index.html", "new\n")
	s.wantFile("blog/post.html", "post")
	s.wantMissing("gone.txt")
	s.wantDraft("")
	if info, err := os.Stat(filepath.Join(s.site, "index.html")); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, %v; want it kept", info.Mode(), err)
	}
	if es, _ := os.ReadDir(s.site); len(es) != 3 {
		t.Errorf("left behind: %v", es)
	}
	if es, _ := os.ReadDir(filepath.Join(s.root, "data", "ai", "blobs")); len(es) != 0 {
		t.Errorf("left in the draft: %v", es)
	}

	vs := s.versions()
	if len(vs) != 1 || vs[0].Reason != "ai" || vs[0].File != "3 files" || vs[0].User != "admin" {
		t.Fatalf("versions = %+v, want one for all changes", vs)
	}
	s.ok("POST", "/api/versions/restore?id="+vs[0].ID, "")
	s.wantFile("index.html", "old\n")
	s.wantFile("gone.txt", "gone")
	s.wantMissing("blog")
}

func TestDraftReset(t *testing.T) {
	s := newServer(t)
	s.write("a.txt", "a")
	s.edit("a.txt", "b")
	s.edit("a.txt", "a") // back to what is on the site
	s.wantDraft("")
	s.edit("new.txt", "x")
	s.ok("DELETE", "/api/ai/file?path=new.txt", "")
	s.wantDraft("")

	s.edit("a.txt", "b")
	s.edit("new.txt", "x")
	s.ok("POST", "/api/ai/reset?path=new.txt", "")
	s.wantDraft("edit a.txt")
	wantStatus(t, s.api("POST", "/api/ai/reset?path=new.txt", ""), 404)
	wantStatus(t, s.api("POST", "/api/ai/reset?path=", ""), 404) // never means "all"
	s.ok("POST", "/api/ai/reset", "")
	s.wantDraft("")
	s.wantFile("a.txt", "a")

	s.edit("a.txt", "b")
	if err := os.WriteFile(filepath.Join(s.root, "data", "ai", "changes.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, s.api("GET", "/api/ai", ""), 409)
	s.ok("POST", "/api/ai/reset", "")
	s.wantDraft("")
}

func TestDraftConflicts(t *testing.T) {
	s := newServer(t)
	s.write("a.txt", "a")
	s.write("b.txt", "b")
	s.edit("a.txt", "from the AI")
	s.edit("b.txt", "from the AI")
	s.edit("new.txt", "from the AI")
	s.edit("dir/x.txt", "from the AI")
	s.ok("PUT", "/api/file?path=a.txt", "from a person")
	s.ok("PUT", "/api/file?path=new.txt", "from a person")
	s.ok("PUT", "/api/file?path=dir", "a file, not a folder")
	s.wantDraft("edit a.txt!, edit b.txt, create dir/x.txt!, create new.txt!")
	r := s.accept(s.draft().Rev)
	wantStatus(t, r, 409)
	if !strings.Contains(r.body, "a.txt, dir/x.txt, new.txt") {
		t.Errorf("error = %s", r.body)
	}
	s.wantFile("a.txt", "from a person")
	s.wantFile("b.txt", "b") // all or nothing

	for _, p := range []string{"a.txt", "dir/x.txt", "new.txt"} {
		s.ok("POST", "/api/ai/reset?path="+p, "")
	}
	wantStatus(t, s.accept(s.draft().Rev), 200)
	s.wantFile("a.txt", "from a person")
	s.wantFile("b.txt", "from the AI")
}

func TestDraftAcceptNeedsReview(t *testing.T) {
	s := newServer(t)
	s.edit("a.txt", "reviewed")
	rev := s.draft().Rev
	wantStatus(t, s.api("POST", "/api/ai/accept?rev="+rev, ""), 403) // a token
	s.edit("a.txt", "changed after the review")
	wantStatus(t, s.accept(rev), 409)
	wantStatus(t, s.accept(""), 409)
	s.wantMissing("a.txt")
	s.ok("POST", "/api/ai/reset", "")
	wantStatus(t, s.accept(s.draft().Rev), 409) // nothing to accept
	wantStatus(t, s.do("GET", s.admin+"/api/ai", ""), 401)
}

// If a file cannot be replaced, those already replaced go back.
func TestDraftAcceptIsUndoneOnFailure(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root ignores file permissions")
	}
	s := newServer(t)
	s.write("a.txt", "a")
	s.write("locked/b.txt", "b")
	s.edit("a.txt", "new")
	s.edit("fresh.txt", "new")
	s.edit("locked/b.txt", "new")
	locked := filepath.Join(s.site, "locked")
	if err := os.Chmod(locked, 0o555); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(locked, 0o755)
	wantStatus(t, s.accept(s.draft().Rev), 500)
	s.wantFile("a.txt", "a")
	s.wantFile("locked/b.txt", "b")
	s.wantMissing("fresh.txt")
	s.wantDraft("edit a.txt, create fresh.txt, edit locked/b.txt")
}

func TestDraftRefuses(t *testing.T) {
	s := newServer(t)
	s.write("dir/a.txt", "a")
	s.write("photo.png", "\x89PNG\x00")
	s.write("big.txt", strings.Repeat("x", maxDraftFile+1))
	for name, target := range map[string]string{"out": s.outside, "alias": filepath.Join(s.site, "dir", "a.txt")} {
		if err := os.Symlink(target, filepath.Join(s.site, name)); err != nil {
			t.Fatal(err)
		}
	}
	s.edit("draft/x.txt", "x")
	for _, c := range []struct {
		method, path, body string
		want               int
	}{
		{"PUT", "", "x", 400},
		{"PUT", "../x", "x", 400},
		{"PUT", "out/x.txt", "x", 400},
		{"GET", "out/secret.txt", "", 400},
		{"PUT", "alias", "x", 409},
		{"PUT", "dir", "x", 409},
		{"PUT", "dir/a.txt/b.txt", "x", 409},
		{"PUT", "draft", "x", 409},
		{"PUT", "draft/x.txt/y", "x", 409},
		{"PUT", ".sctmp-x", "x", 400},
		{"PUT", "bin", "a\x00b", 422},
		{"PUT", "photo.png", "x", 422},
		{"PUT", "big.txt", "x", 422},
		{"PUT", "new.txt", strings.Repeat("x", maxDraftFile+1), 413},
		{"GET", "photo.png", "", 422},
		{"DELETE", "nope.txt", "", 404},
		{"DELETE", "dir", "", 409},
	} {
		if r := s.api(c.method, "/api/ai/file?path="+url.QueryEscape(c.path), c.body); r.status != c.want {
			t.Errorf("%s %q: status %d, want %d: %s", c.method, c.path, r.status, c.want, r.body)
		}
	}
	s.wantDraft("create draft/x.txt")
	s.ok("DELETE", "/api/ai/file?path=photo.png", "") // deleting needs no look inside
	if r := s.ok("GET", "/api/ai/diff?path=photo.png", ""); r.body != `{"hunks":[],"text":false}` {
		t.Errorf("diff = %s", r.body)
	}
}

func TestDraftVersionsCountSeparately(t *testing.T) {
	s := newServer(t)
	s.ok("PUT", "/api/settings", `{"keepVersions":2}`)
	for _, v := range []string{"one", "two", "three"} {
		upload(s, file{"v.txt", v})
	}
	for _, v := range []string{"four", "five", "six"} {
		s.edit("v.txt", v)
		wantStatus(t, s.accept(s.draft().Rev), 200)
	}
	var got []string
	for _, v := range s.versions() {
		got = append(got, v.Reason)
	}
	if strings.Join(got, " ") != "ai ai upload upload" {
		t.Errorf("versions = %v", got)
	}
}

func TestDraftNotConfigured(t *testing.T) {
	s := newServer(t, "AI_DIR=")
	if s.draft().Available {
		t.Error("available without AI_DIR")
	}
	wantStatus(t, s.api("PUT", "/api/ai/file?path=a.txt", "x"), 409)
}

func TestDraftWithoutVersions(t *testing.T) {
	s := newServer(t, "VERSIONS_DIR=")
	s.edit("a.txt", "x")
	d := s.draft()
	if d.CanUndo {
		t.Error("canUndo without version history")
	}
	wantStatus(t, s.accept(d.Rev), 200)
	s.wantFile("a.txt", "x")
}

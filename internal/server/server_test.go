package server

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Most tests are black-box: TestMain builds the binary, then each test starts it on free ports with
// its own temp folder and talks HTTP to it.

const testPassword = "correct-horse"

var binary string

func TestMain(m *testing.M) { os.Exit(run(m)) }

func run(m *testing.M) int {
	dir, err := os.MkdirTemp("", "sctest-")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(dir)
	binary = filepath.Join(dir, "serverchen")
	args := []string{"build", "-o", binary}
	if os.Getenv("GOCOVERDIR") != "" {
		args = append(args, "-cover")
	}
	if out, err := exec.Command("go", append(args, "../..")...).CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "build failed: %v\n%s", err, out)
		return 1
	}
	return m.Run()
}

type server struct {
	t          *testing.T
	root       string // holds everything below
	site       string // the content folder
	outside    string // a folder next to it, with secret.txt, that must stay unreachable
	admin, pub string // base URLs
	sitePort   int
	env        []string
	token      string // API token of the first user, see api
	cmd        *exec.Cmd
	out        bytes.Buffer
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// newServer starts a server with an empty site. env entries ("NAME=value") override the defaults.
func newServer(t *testing.T, env ...string) *server {
	t.Helper()
	root := t.TempDir()
	adminPort, sitePort := freePort(t), freePort(t)
	s := &server{
		t: t, root: root, site: filepath.Join(root, "site"), outside: filepath.Join(root, "outside"),
		admin: fmt.Sprintf("http://127.0.0.1:%d", adminPort), pub: fmt.Sprintf("http://127.0.0.1:%d", sitePort),
		sitePort: sitePort,
	}
	for _, d := range []string{s.site, s.outside} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	s.write("../outside/secret.txt", "secret")
	s.env = append([]string{
		"PATH=" + os.Getenv("PATH"), "GOCOVERDIR=" + os.Getenv("GOCOVERDIR"), "TMPDIR=" + root,
		"ADMIN_PASSWORD=" + testPassword, "SITE_DIR=" + s.site, "SITE_HOST=127.0.0.1",
		fmt.Sprintf("ADMIN_PORT=%d", adminPort), fmt.Sprintf("SITE_PORT=%d", sitePort),
		"MAX_EXTRACT_MB=1", "VERSIONS_DIR=" + filepath.Join(root, "versions"),
		"USERS_FILE=" + filepath.Join(root, "data", "users.json"),
		"AI_DIR=" + filepath.Join(root, "data", "ai"),
	}, env...)
	s.start()
	t.Cleanup(func() {
		s.stop()
		if t.Failed() {
			t.Logf("server output:\n%s", s.out.String())
		}
	})
	return s
}

func (s *server) start() {
	s.t.Helper()
	s.cmd = exec.Command(binary)
	s.cmd.Env, s.cmd.Stdout, s.cmd.Stderr = s.env, &s.out, &s.out
	if err := s.cmd.Start(); err != nil {
		s.t.Fatal(err)
	}
	for _, base := range []string{s.admin, s.pub} {
		for i := 0; ; i++ {
			c, err := net.Dial("tcp", strings.TrimPrefix(base, "http://"))
			if err == nil {
				c.Close()
				break
			}
			if i > 200 {
				s.stop()
				s.t.Fatalf("server did not start:\n%s", s.out.String())
			}
			time.Sleep(25 * time.Millisecond)
		}
	}
}

// stop shuts the server down cleanly, as Docker does, and waits for it. Safe to call twice.
func (s *server) stop() {
	if s.cmd != nil {
		s.cmd.Process.Signal(syscall.SIGTERM)
		s.cmd.Wait()
		s.cmd = nil
	}
}

type response struct {
	status int
	header http.Header
	body   string
}

// do sends a request. headers are "Name: value" strings.
func (s *server) do(method, url, body string, headers ...string) response {
	s.t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		s.t.Fatal(err)
	}
	for _, h := range headers {
		k, v, _ := strings.Cut(h, ": ")
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		s.t.Fatal(err)
	}
	return response{res.StatusCode, res.Header, string(b)}
}

// api calls the admin API with a token of the first user; get fetches from the public site.
func (s *server) api(method, path, body string, headers ...string) response {
	s.t.Helper()
	if s.token == "" {
		s.token = s.newToken(s.session(firstUser, testPassword))
	}
	return s.do(method, s.admin+path, body, append([]string{"Authorization: Bearer " + s.token}, headers...)...)
}

func (s *server) get(path string, headers ...string) response {
	s.t.Helper()
	return s.do("GET", s.pub+path, "", headers...)
}

// ok calls the API and fails the test unless it answers 200.
func (s *server) ok(method, path, body string) response {
	s.t.Helper()
	r := s.api(method, path, body)
	if r.status != 200 {
		s.t.Fatalf("%s %s: status %d: %s", method, path, r.status, r.body)
	}
	return r
}

func (s *server) login(password string) response {
	s.t.Helper()
	return s.loginAs(firstUser, password)
}

func (s *server) loginAs(user, password string) response {
	s.t.Helper()
	b, _ := json.Marshal(map[string]string{"username": user, "password": password})
	return s.do("POST", s.admin+"/api/login", string(b))
}

// session logs in and returns the Cookie header.
func (s *server) session(user, password string) string {
	s.t.Helper()
	r := s.loginAs(user, password)
	if r.status != 200 {
		s.t.Fatalf("login as %s: status %d: %s", user, r.status, r.body)
	}
	return "Cookie: " + strings.SplitN(r.header.Get("Set-Cookie"), ";", 2)[0]
}

func (s *server) newToken(cookie string) string {
	s.t.Helper()
	r := s.do("POST", s.admin+"/api/tokens", `{"name":"test"}`, cookie)
	var out struct{ Token string }
	decode(s.t, r, &out)
	if r.status != 200 || out.Token == "" {
		s.t.Fatalf("create token: status %d: %s", r.status, r.body)
	}
	return out.Token
}

// names lists a site folder through the API.
func (s *server) names(path string) []string {
	s.t.Helper()
	var l struct{ Entries []Entry }
	decode(s.t, s.ok("GET", "/api/files?path="+url.QueryEscape(path), ""), &l)
	out := []string{}
	for _, e := range l.Entries {
		out = append(out, e.Name)
	}
	return out
}

func (s *server) versions() []Version {
	s.t.Helper()
	var l struct{ Versions []Version }
	decode(s.t, s.ok("GET", "/api/versions", ""), &l)
	return l.Versions
}

// Direct access to the content folder on disk.
func (s *server) write(rel, content string) {
	s.t.Helper()
	p := filepath.Join(s.site, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		s.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		s.t.Fatal(err)
	}
}

func (s *server) wantFile(rel, want string) {
	s.t.Helper()
	b, err := os.ReadFile(filepath.Join(s.site, rel))
	if err != nil || string(b) != want {
		s.t.Errorf("%s = %q, %v; want %q", rel, b, err, want)
	}
}

func (s *server) wantMissing(rel string) {
	s.t.Helper()
	if _, err := os.Lstat(filepath.Join(s.site, rel)); !os.IsNotExist(err) {
		s.t.Errorf("%s exists, want it missing (err %v)", rel, err)
	}
}

func wantStatus(t *testing.T, r response, want int) {
	t.Helper()
	if r.status != want {
		t.Errorf("status %d, want %d; body: %.200s", r.status, want, r.body)
	}
}

func decode(t *testing.T, r response, v any) {
	t.Helper()
	if err := json.Unmarshal([]byte(r.body), v); err != nil {
		t.Fatalf("bad JSON %q: %v", r.body, err)
	}
}

// file is one archive entry. A slice keeps the order, and allows hostile names.
type file struct{ name, content string }

func makeZip(t *testing.T, files ...file) string {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, f := range files {
		e, err := w.Create(f.name)
		if err != nil {
			t.Fatal(err)
		}
		io.WriteString(e, f.content)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func makeTgz(t *testing.T, mtime time.Time, files ...file) string {
	t.Helper()
	var hs []tar.Header
	var bodies []string
	for _, f := range files {
		hs = append(hs, tar.Header{Name: f.name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(f.content)), ModTime: mtime})
		bodies = append(bodies, f.content)
	}
	return makeTar(t, hs, bodies)
}

func makeTar(t *testing.T, headers []tar.Header, bodies []string) string {
	t.Helper()
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	w := tar.NewWriter(gz)
	for i := range headers {
		if err := w.WriteHeader(&headers[i]); err != nil {
			t.Fatal(err)
		}
		io.WriteString(w, bodies[i])
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	gz.Close()
	return b.String()
}

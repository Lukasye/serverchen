package server

import (
	"context"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestRefusesBadConfig(t *testing.T) {
	example, err := os.ReadFile("../../.env.example")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^ADMIN_PASSWORD=(.*)$`).FindSubmatch(example)
	if m == nil {
		t.Fatal(".env.example has no ADMIN_PASSWORD")
	}
	for _, c := range []struct{ env, want string }{
		{"ADMIN_PASSWORD=", "ADMIN_PASSWORD must be set"},
		{"ADMIN_PASSWORD=short", "ADMIN_PASSWORD must be set"},
		{"ADMIN_PASSWORD=" + string(m[1]), "example value"},
		{"USERS_FILE=server.go", "USERS_FILE server.go is damaged"},
		{"ADMIN_PORT=0", "ADMIN_PORT must be 1-65535"},
		{"SITE_PORT=http", "SITE_PORT must be 1-65535"},
		{"SITE_PUBLIC_PORT=70000", "SITE_PUBLIC_PORT must be 1-65535"},
		{"SITE_PORT=9090", "SITE_PORT and ADMIN_PORT must differ"},
		{"MAX_UPLOAD_MB=lots", "MAX_UPLOAD_MB must be a positive number"},
		{"MAX_EXTRACT_MB=-1", "MAX_EXTRACT_MB must be a positive number"},
	} {
		t.Run(c.env, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, binary)
			cmd.Env = []string{"ADMIN_PASSWORD=" + testPassword, "SITE_DIR=" + t.TempDir(), "GOCOVERDIR=" + os.Getenv("GOCOVERDIR"), c.env}
			out, _ := cmd.CombinedOutput()
			if cmd.ProcessState.ExitCode() != 1 || !strings.Contains(string(out), c.want) {
				t.Errorf("exit code %d, output %q; want 1 and %q", cmd.ProcessState.ExitCode(), out, c.want)
			}
		})
	}
}

func TestSweepsLeftoversAtStart(t *testing.T) {
	s := newServer(t)
	s.stop()
	s.write(".sctmp-crashed/a.txt", "x")
	s.write("a.txt", "a")
	s.start()
	s.wantMissing(".sctmp-crashed")
	s.wantFile("a.txt", "a")
}

func TestInfoAndAccessLog(t *testing.T) {
	s := newServer(t, "LOG_REQUESTS=1", "SITE_PUBLIC_PORT=1234", "SITE_PUBLIC_URL=https://example.com")
	r := s.ok("GET", "/api/info?token=do-not-log", "")
	if !strings.Contains(r.body, `"sitePort":1234`) || !strings.Contains(r.body, `"publicUrl":"https://example.com"`) {
		t.Errorf("info = %s", r.body)
	}
	s.stop()
	if log := s.out.String(); !strings.Contains(log, "GET /api/info 200") || strings.Contains(log, "do-not-log") {
		t.Errorf("log = %s", log)
	}
}

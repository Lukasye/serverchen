// Package e2e drives the admin page in a real, headless Chrome. It is a separate module so that
// serverchen itself keeps having no dependencies.
package e2e

import (
	"archive/zip"
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base32"
	bin "encoding/binary"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

const password = "correct-horse"

var binary string

func TestMain(m *testing.M) { os.Exit(run(m)) }

func run(m *testing.M) int {
	dir, err := os.MkdirTemp("", "sce2e-")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(dir)
	binary = filepath.Join(dir, "serverchen")
	build := exec.Command("go", "build", "-o", binary, ".")
	build.Dir = ".."
	if out, err := build.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "build failed: %v\n%s", err, out)
		return 1
	}
	return m.Run()
}

// ui is a browser tab showing the admin page of a fresh server.
type ui struct {
	t          *testing.T
	ctx        context.Context
	site       string // content folder
	admin, pub string // base URLs
	promptText string // typed into the next prompt(); dialogs are always accepted
}

func freePort(t *testing.T) int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func open(t *testing.T, env ...string) *ui {
	t.Helper()
	adminPort, sitePort := freePort(t), freePort(t)
	root := t.TempDir()
	u := &ui{t: t, site: filepath.Join(root, "site"),
		admin: fmt.Sprintf("http://127.0.0.1:%d", adminPort), pub: fmt.Sprintf("http://127.0.0.1:%d", sitePort)}

	srv := exec.Command(binary)
	srv.Env = []string{"ADMIN_PASSWORD=" + password, "TMPDIR=" + root, "SITE_DIR=" + u.site, "SITE_HOST=127.0.0.1",
		fmt.Sprintf("ADMIN_PORT=%d", adminPort), fmt.Sprintf("SITE_PORT=%d", sitePort), "VERSIONS_DIR=" + filepath.Join(root, "versions"),
		"AI_DIR=" + filepath.Join(root, "ai")}
	srv.Env = append(srv.Env, env...)
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Process.Signal(os.Interrupt); srv.Wait() })
	for i := 0; ; i++ {
		c, err := net.Dial("tcp", strings.TrimPrefix(u.admin, "http://"))
		if err == nil {
			c.Close()
			break
		}
		if i > 200 {
			t.Fatal("server did not start")
		}
		time.Sleep(25 * time.Millisecond)
	}

	ctx, cancel := chromedp.NewContext(context.Background())
	t.Cleanup(cancel)
	if err := chromedp.Do(ctx); err != nil { // starts Chrome; it lives as long as the context of this call
		t.Fatalf("cannot start Chrome: %v", err)
	}
	u.ctx, cancel = context.WithTimeout(ctx, 30*time.Second)
	t.Cleanup(cancel)
	dialogs := chromedp.Events(u.ctx, page.JavascriptDialogOpening)
	go func() {
		for _, err := range dialogs {
			if err != nil {
				return
			}
			chromedp.Call(u.ctx, page.HandleJavaScriptDialog, page.HandleJavaScriptDialogParams{Accept: true, PromptText: u.promptText})
		}
	}()
	u.do(chromedp.Navigate(u.admin), chromedp.WaitVisible(chromedp.CSS("#password")))
	// The Content-Security-Policy must not block anything that the page needs.
	u.do(chromedp.Evaluate[chromedp.Void](`window.blocked = [], addEventListener('securitypolicyviolation', e => blocked.push(e.violatedDirective + ' ' + e.blockedURI)), undefined`))
	t.Cleanup(func() {
		if got, err := chromedp.Run(u.ctx, chromedp.Evaluate[string](`(window.blocked || []).join(', ')`)); err == nil && got != "" {
			t.Errorf("blocked by the Content-Security-Policy: %s", got)
		}
	})
	return u
}

func openLoggedIn(t *testing.T, env ...string) *ui {
	t.Helper()
	u := open(t, env...)
	u.login(password)
	u.do(chromedp.WaitVisible(chromedp.CSS("#paneFiles")))
	return u
}

func (u *ui) do(actions ...chromedp.Action[chromedp.Void]) {
	u.t.Helper()
	if err := chromedp.Do(u.ctx, actions...); err != nil {
		u.t.Fatal(err)
	}
}

func (u *ui) click(sel string) {
	u.t.Helper()
	u.do(chromedp.Click(chromedp.CSS(sel), chromedp.NodeVisible))
}

// clickText clicks the button or link with exactly this text.
func (u *ui) clickText(text string) {
	u.t.Helper()
	u.do(chromedp.Click(fmt.Sprintf(`//*[self::button or self::a][normalize-space()=%q]`, text), chromedp.NodeVisible))
}

func (u *ui) login(pw string) {
	u.t.Helper()
	u.loginAs("admin", pw)
}

func (u *ui) loginAs(user, pw string) {
	u.t.Helper()
	u.do(chromedp.SetValue(chromedp.CSS("#username"), user), chromedp.SetValue(chromedp.CSS("#password"), pw), chromedp.Click(chromedp.CSS("#loginForm button")))
}

// wait polls until the JavaScript expression is true.
func (u *ui) wait(what, js string) {
	u.t.Helper()
	_, err := chromedp.Run(u.ctx, chromedp.Poll[bool](js, chromedp.WithPollingInterval(100*time.Millisecond), chromedp.WithPollingTimeout(5*time.Second)))
	if err != nil {
		state, _ := chromedp.Run(u.ctx, chromedp.Evaluate[string](`document.body.innerText`))
		u.t.Fatalf("waiting for %s: %v\npage:\n%s", what, err, state)
	}
}

func (u *ui) waitText(sel, text string) {
	u.t.Helper()
	u.wait(fmt.Sprintf("%q in %s", text, sel), fmt.Sprintf(`!!document.querySelector(%q)?.textContent.includes(%q)`, sel, text))
}

// upload picks a zip with one file, index.html, in the Files tab.
func (u *ui) upload(name, index string) {
	u.t.Helper()
	p := filepath.Join(u.t.TempDir(), name)
	f, err := os.Create(p)
	if err != nil {
		u.t.Fatal(err)
	}
	w := zip.NewWriter(f)
	e, _ := w.Create("site/index.html") // wrapped in a folder: "strip" is ticked by default
	e.Write([]byte(index))
	if err := w.Close(); err != nil {
		u.t.Fatal(err)
	}
	f.Close()
	u.do(chromedp.SetUploadFiles(chromedp.CSS("#archive"), []string{p}))
	u.waitText("#msg", "Extracted "+name)
}

func (u *ui) wantIndex(want string) {
	u.t.Helper()
	if b, err := os.ReadFile(filepath.Join(u.site, "index.html")); err != nil || string(b) != want {
		u.t.Errorf("index.html = %q, %v; want %q", b, err, want)
	}
}

func TestLoginAndLogout(t *testing.T) {
	u := open(t)
	u.login("wrong")
	u.waitText("#msg", "wrong user name or password")
	u.login(password)
	u.do(chromedp.WaitVisible(chromedp.CSS("#app")))
	u.do(chromedp.Reload(), chromedp.WaitVisible(chromedp.CSS("#app"))) // the session survives a reload
	u.click("#logout")
	u.do(chromedp.WaitVisible(chromedp.CSS("#loginForm")))
	u.do(chromedp.Reload(), chromedp.WaitVisible(chromedp.CSS("#loginForm")))
}

func TestFilesTab(t *testing.T) {
	u := openLoggedIn(t)
	u.waitText("#list", "(empty)")
	u.promptText = "photos"
	u.click("#mkdir")
	u.waitText("#list", "photos/")
	u.clickText("photos/")
	u.waitText("#cwd", "/photos")
	u.upload("album.zip", "album")
	u.waitText("#list", "index.html")
	u.click("#up")
	u.waitText("#list", "photos/")
	u.clickText("Delete")
	u.waitText("#list", "(empty)")
	if _, err := os.Stat(filepath.Join(u.site, "photos")); !os.IsNotExist(err) {
		t.Errorf("photos still exists: %v", err)
	}
}

func TestUploadPreviewRestore(t *testing.T) {
	u := openLoggedIn(t)
	u.upload("one.zip", "<h1>one</h1>")
	u.wantIndex("<h1>one</h1>")

	u.click("#tabPreview")
	u.wait("the preview address", fmt.Sprintf(`document.querySelector('#frame').src === %q`, u.pub+"/"))
	// Clicking the tab again reloads the numbers.
	u.wait("the preview to count as a visit", `(document.querySelector('#tabStatus').click(), /Page views: [1-9]/.test(document.querySelector('#totals').textContent))`)

	u.click("#tabFiles")
	u.upload("two.zip", "<h1>two</h1>")
	u.wantIndex("<h1>two</h1>")
	u.click("#tabSettings")
	u.waitText("#verList", "before uploading two.zip")
	u.clickText("Restore")
	u.waitText("#msg", "Restored")
	u.wantIndex("<h1>one</h1>")
	u.waitText("#verList", "before restoring")
}

func TestUsersTab(t *testing.T) {
	u := openLoggedIn(t)
	text := func(sel string) string {
		t.Helper()
		s, err := chromedp.Run(u.ctx, chromedp.Evaluate[string](fmt.Sprintf(`document.querySelector(%q).textContent`, sel)))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	u.click("#tabUsers")
	u.waitText("#userList", "admin")
	u.wait("the warning that users are not saved", `!document.querySelector('#usersUnsaved').hidden`)
	u.do(chromedp.SetValue(chromedp.CSS("#newUser"), "bob"), chromedp.Click(chromedp.CSS("#userForm button")))
	u.waitText("#msg", "Added bob")
	u.waitText("#userList", "has not chosen a password yet")
	generated := text("#userSecret code")

	u.do(chromedp.SetValue(chromedp.CSS("#newToken"), "deploy"), chromedp.Click(chromedp.CSS("#tokenForm button")))
	u.waitText("#tokenList", "deploy")
	if s := text("#tokenSecret code"); !strings.HasPrefix(s, "sct_") {
		t.Errorf("token = %q", s)
	}
	u.clickText("Revoke")
	u.waitText("#tokenList", "(no tokens)")

	// Bob must choose a password before anything else.
	u.click("#logout")
	u.do(chromedp.WaitVisible(chromedp.CSS("#loginForm")))
	u.loginAs("bob", generated)
	u.do(chromedp.WaitVisible(chromedp.CSS("#firstForm")))
	u.do(chromedp.SetValue(chromedp.CSS("#firstPw"), "bobs-own-password"), chromedp.SetValue(chromedp.CSS("#firstPw2"), "typo"))
	u.click("#firstForm button")
	u.waitText("#msg", "the two new passwords differ")
	u.do(chromedp.SetValue(chromedp.CSS("#firstPw2"), "bobs-own-password"))
	u.click("#firstForm button")
	u.do(chromedp.WaitVisible(chromedp.CSS("#paneFiles")))
	u.waitText("#whoami", "bob")

	u.click("#tabUsers")
	u.waitText("#userList", "admin")
	u.do(chromedp.SetValue(chromedp.CSS("#curPw"), "bobs-own-password"), chromedp.SetValue(chromedp.CSS("#newPw"), "bobs-next-password"),
		chromedp.SetValue(chromedp.CSS("#newPw2"), "bobs-next-password"))
	u.click("#pwForm button")
	u.waitText("#msg", "Password changed")
	u.clickText("Remove") // the only other user: admin
	u.waitText("#msg", "Removed admin")
}

// totpCode is what an authenticator app does (RFC 6238). The server accepts one step more or less.
func totpCode(t *testing.T, key string, offset int64) string {
	t.Helper()
	secret, err := base32.StdEncoding.DecodeString(strings.ReplaceAll(key, " ", ""))
	if err != nil {
		t.Fatal(err)
	}
	m := hmac.New(sha1.New, secret)
	msg := make([]byte, 8)
	bin.BigEndian.PutUint64(msg, uint64(time.Now().Unix()/30+offset))
	m.Write(msg)
	h := m.Sum(nil)
	return fmt.Sprintf("%06d", bin.BigEndian.Uint32(h[h[19]&15:])&0x7fffffff%1_000_000)
}

func TestTwoFactorLogin(t *testing.T) {
	u := openLoggedIn(t)
	key := func() string {
		t.Helper()
		u.do(chromedp.WaitVisible(chromedp.CSS("#totpForm")))
		s, err := chromedp.Run(u.ctx, chromedp.Evaluate[string](`document.querySelector('#totpKey').textContent`))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	u.click("#tabUsers")
	u.waitText("#totpState", "off")
	u.click("#totpSetup")
	key()
	u.click("#totpCancel")
	u.waitText("#totpState", "off")
	u.click("#totpSetup")
	k := key()
	u.wait("the QR code", `document.querySelector('#totpQr path').getBBox().width === 41`)
	u.do(chromedp.SetValue(chromedp.CSS("#totpCode"), "000"))
	u.click("#totpForm .solid")
	u.waitText("#msg", "wrong code")
	u.do(chromedp.SetValue(chromedp.CSS("#totpCode"), totpCode(t, k, 0)))
	u.click("#totpForm .solid")
	u.waitText("#totpState", "on")

	u.click("#totpAll")
	u.waitText("#msg", "All users must now use two-factor login")
	u.do(chromedp.SetValue(chromedp.CSS("#newUser"), "bob"), chromedp.Click(chromedp.CSS("#userForm button")))
	u.waitText("#msg", "Added bob")
	generated, err := chromedp.Run(u.ctx, chromedp.Evaluate[string](`document.querySelector('#userSecret code').textContent`))
	if err != nil {
		t.Fatal(err)
	}

	u.click("#logout")
	u.do(chromedp.WaitVisible(chromedp.CSS("#loginForm")))
	u.login(password)
	u.waitText("#msg", "enter the code from your authenticator app")
	u.do(chromedp.SetValue(chromedp.CSS("#code"), totpCode(t, k, 1)))
	u.click("#loginForm button")
	u.do(chromedp.WaitVisible(chromedp.CSS("#paneFiles")))

	// A new user is led through both steps.
	u.click("#logout")
	u.do(chromedp.WaitVisible(chromedp.CSS("#loginForm")))
	u.wait("the code field to be gone", `document.querySelector('#code').hidden`)
	u.loginAs("bob", generated)
	u.do(chromedp.WaitVisible(chromedp.CSS("#firstForm")))
	u.do(chromedp.SetValue(chromedp.CSS("#firstPw"), "bobs-own-password"), chromedp.SetValue(chromedp.CSS("#firstPw2"), "bobs-own-password"))
	u.click("#firstForm button")
	k = key()
	u.wait("no way around it", `document.querySelector('#totpCancel').hidden`)
	if dir := os.Getenv("SHOTS"); dir != "" {
		u.shot(filepath.Join(dir, "setup.png"))
	}
	u.do(chromedp.SetValue(chromedp.CSS("#totpCode"), totpCode(t, k, 0)))
	u.click("#totpForm .solid")
	u.do(chromedp.WaitVisible(chromedp.CSS("#paneFiles")))
	u.click("#tabUsers")
	u.waitText("#userList", "two-factor on")
	if dir := os.Getenv("SHOTS"); dir != "" {
		u.shot(filepath.Join(dir, "users2.png"))
	}
	u.clickText("Reset two-factor")
	u.waitText("#msg", "Two-factor login reset for admin")
}

func (u *ui) shot(p string) {
	b, err := chromedp.Run(u.ctx, chromedp.Screenshot(chromedp.CSS("body")))
	if err != nil {
		u.t.Fatal(err)
	}
	os.WriteFile(p, b, 0o644)
}

func TestSettingsTab(t *testing.T) {
	u := openLoggedIn(t)
	u.click("#tabSettings")
	u.wait("the settings to load", `document.querySelector('#thrMax').value === '120'`)
	u.click("#thrOn")
	u.do(chromedp.SetValue(chromedp.CSS("#thrMax"), "42"))
	u.click("#thrSave")
	u.waitText("#msg", "Throttling saved")
	u.do(chromedp.SetValue(chromedp.CSS("#keepN"), "999"))
	u.click("#keepSave")
	u.waitText("#msg", "versions to keep must be a whole number from 0 to 100")

	u.do(chromedp.Reload(), chromedp.WaitVisible(chromedp.CSS("#app")))
	u.click("#tabSettings")
	u.wait("the saved settings", `document.querySelector('#thrOn').checked && document.querySelector('#thrMax').value === '42' && document.querySelector('#keepN').value === '5'`)
}

func TestAiTab(t *testing.T) {
	u := openLoggedIn(t)
	u.upload("one.zip", "<h1>one</h1>\n")
	// No AI is connected yet, so the page itself proposes the changes.
	propose := func(path, content string) {
		t.Helper()
		u.do(chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`api('PUT', '/api/ai/file?path=%s', %q, 'text/plain'), undefined`, path, content)))
		u.wait("the change to "+path, fmt.Sprintf(`(document.querySelector('#aiReload').click(), document.querySelector('#aiList').textContent.includes(%q))`, path))
	}
	u.click("#tabAi")
	u.waitText("#aiList", "No pending changes.")
	u.wait("Accept to be off", `document.querySelector('#aiAccept').disabled`)
	propose("index.html", "<h1>two</h1>\n")
	propose("extra.html", "<script>document.title = 'hacked'</script>")
	u.waitText("#aiList .del", "- <h1>one</h1>")
	u.wait("the new line", `[...document.querySelectorAll('#aiList .add')].some(e => e.textContent === '+ <h1>two</h1>')`)
	if dir := os.Getenv("SHOTS"); dir != "" {
		u.shot(filepath.Join(dir, "ai.png"))
	}
	u.wantIndex("<h1>one</h1>\n")

	u.clickText("Discard") // the first one: extra.html
	u.waitText("#msg", "Discarded extra.html")
	u.click("#aiAccept")
	u.waitText("#msg", "The changes are live")
	u.waitText("#aiList", "No pending changes.")
	u.wantIndex("<h1>two</h1>\n")
	u.click("#tabSettings")
	u.waitText("#verList", "before AI changes to index.html by admin")

	u.click("#tabAi")
	propose("index.html", "<h1>three</h1>\n")
	u.click("#aiReset")
	u.waitText("#msg", "All pending changes dropped")
	u.wantIndex("<h1>two</h1>\n")
}

func TestAiChat(t *testing.T) {
	// A stand-in for Claude: it writes a file, then says so.
	step := 0
	claude := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		event := func(s string) { fmt.Fprintf(w, "data: %s\n\n", s) }
		if step++; step == 1 {
			event(`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"c1","name":"write_file","input":{}}}`)
			event(`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"path\":\"index.html\",\"content\":\"<h1>from the AI</h1>\"}"}}`)
			event(`{"type":"message_delta","delta":{"stop_reason":"tool_use"}}`)
		} else {
			event(`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
			event(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"I made a "}}`)
			event(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"<b>page</b>."}}`)
			event(`{"type":"message_delta","delta":{"stop_reason":"end_turn"}}`)
		}
		event(`{"type":"message_stop"}`)
	}))
	defer claude.Close()
	u := openLoggedIn(t, "ANTHROPIC_BASE_URL="+claude.URL)
	u.click("#tabAi")
	u.waitText("#chatState", "Set up the AI in Settings")
	u.click("#tabSettings")
	u.waitText("#aiKeyState", "not set up")
	u.do(chromedp.SetValue(chromedp.CSS("#aiKey"), "sk-test"))
	u.click("#aiForm .solid")
	u.waitText("#aiKeyState", "using Claude, claude-opus-5-6")
	u.wait("the key to be gone from the page", `document.querySelector('#aiKey').value === ''`)

	u.click("#tabAi")
	u.wait("the chat to be ready", `!document.querySelector('#chatSend').disabled`)
	u.do(chromedp.SetValue(chromedp.CSS("#chatText"), "Make a page"))
	u.click("#chatSend")
	u.waitText("#chatLines .ai", "I made a <b>page</b>.")
	u.waitText("#chatLines .tool", "Write index.html")
	u.waitText("#aiList", "+ <h1>from the AI</h1>")
	u.waitText("#chatState", "tokens")
	if dir := os.Getenv("SHOTS"); dir != "" {
		u.shot(filepath.Join(dir, "chat.png"))
	}
	u.wait("Accept to be on", `!document.querySelector('#aiAccept').disabled`)
	u.click("#aiAccept")
	u.waitText("#msg", "The changes are live")
	u.wantIndex("<h1>from the AI</h1>")

	u.do(chromedp.Reload(), chromedp.WaitVisible(chromedp.CSS("#app")))
	u.click("#tabAi")
	u.waitText("#chatLines", "Make a page") // the chat survives a reload
	u.click("#chatNew")
	u.wait("an empty chat", `!document.querySelector('#chatLines').firstChild`)

	u.click("#tabSettings")
	u.waitText("#aiKeyState", "using Claude")
	u.wait("Ollama to be chosen", `(document.querySelector('#aiProvider').value = 'ollama', document.querySelector('#aiProvider').onchange(), true)`)
	u.wait("the fields for Ollama", `document.querySelector('#aiKey').hidden && !document.querySelector('#aiUrl').hidden`)
	u.do(chromedp.SetValue(chromedp.CSS("#aiModel"), "gemma4"))
	u.click("#aiForm .solid")
	u.waitText("#aiKeyState", "using Ollama, gemma4")
	if dir := os.Getenv("SHOTS"); dir != "" {
		u.shot(filepath.Join(dir, "settings.png"))
	}
}

func TestAiPreview(t *testing.T) {
	u := openLoggedIn(t)
	u.upload("one.zip", "<h1>one</h1>\n")
	propose := func(path, content string) {
		t.Helper()
		u.do(chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`api('PUT', '/api/ai/file?path=%s', %q, 'text/plain'), undefined`, path, content)))
		u.wait("the change to "+path, fmt.Sprintf(`(document.querySelector('#aiReload').click(), document.querySelector('#aiList').textContent.includes(%q))`, path))
	}
	u.click("#tabAi")
	u.wait("Preview to be off", `document.querySelector('#aiPreview').disabled`)
	propose("look.css", "h1 { color: rgb(1, 2, 3); }")
	propose("part.mjs", "export const word = 'module';")
	// The page reports what it can reach.
	propose("index.html", `<!doctype html><link rel="stylesheet" href="/look.css"><h1>two</h1><script type="module">
import { word } from "/part.mjs";
const attempt = async f => { try { return String(await f()); } catch { return 'blocked'; } };
parent.postMessage([word, getComputedStyle(document.querySelector('h1')).color, origin,
  await attempt(() => parent.document.title), await attempt(() => document.cookie),
  await attempt(async () => (await fetch('/api' + '/files')).status),
  await attempt(() => { top.location.href = 'about:blank'; return 'moved'; })].join('|'), '*');
</script>`)
	u.do(chromedp.Evaluate[chromedp.Void](`addEventListener('message', e => { window.report = e.data; }), undefined`))
	u.click("#aiPreview")
	u.wait("the report of the page", `window.report === 'module|rgb(1, 2, 3)|null|blocked|blocked|blocked|blocked'`)
	if dir := os.Getenv("SHOTS"); dir != "" {
		u.shot(filepath.Join(dir, "preview.png"))
	}
	u.do(chromedp.Evaluate[chromedp.Void](`window.report = '', undefined`))
	propose("look.css", "h1 { color: rgb(4, 5, 6); }")
	u.wait("the preview to follow the changes", `(window.report || '').includes('rgb(4, 5, 6)')`)
	u.wantIndex("<h1>one</h1>\n")
	u.click("#aiAccept")
	u.waitText("#msg", "The changes are live")
	u.wait("the preview to close", `document.querySelector('#aiShown').hidden`)
}

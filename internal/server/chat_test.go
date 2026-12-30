package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Lukasye/serverchen/internal/llm"
)

// fakeClaude answers each request with the next of its scripted replies and records what it was sent.
type fakeClaude struct {
	*httptest.Server
	mu       sync.Mutex
	replies  []http.HandlerFunc
	requests []claudeRequest
	headers  []http.Header
}

type claudeRequest struct {
	Model    string
	System   string
	Messages []struct {
		Role    string
		Content []map[string]any
	}
}

func newFakeClaude(t *testing.T, replies ...http.HandlerFunc) *fakeClaude {
	f := &fakeClaude{replies: replies}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var req claudeRequest
		if err := json.Unmarshal(b, &req); err != nil || r.URL.Path != "/v1/messages" {
			t.Errorf("bad request to %s: %v: %s", r.URL.Path, err, b)
		}
		f.mu.Lock()
		f.requests, f.headers = append(f.requests, req), append(f.headers, r.Header)
		var next http.HandlerFunc
		if len(f.replies) > 0 {
			next, f.replies = f.replies[0], f.replies[1:]
		}
		f.mu.Unlock()
		if next == nil {
			t.Error("more requests than expected")
			w.WriteHeader(400)
			return
		}
		next(w, r)
	}))
	t.Cleanup(f.Close)
	return f
}

func sse(w http.ResponseWriter, v any) {
	b, _ := json.Marshal(v)
	fmt.Fprintf(w, "event: x\ndata: %s\n\n", b)
	w.(http.Flusher).Flush()
}

type obj = map[string]any

func say(text string) obj { return obj{"type": "text", "text": text} }
func call(id, name string, in obj) obj {
	return obj{"type": "tool_use", "id": id, "name": name, "input": in}
}

// says streams the blocks in small pieces, as Claude does.
func says(stop string, blocks ...obj) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		sse(w, obj{"type": "message_start", "message": obj{"content": []any{}, "usage": obj{"input_tokens": 10, "cache_read_input_tokens": 5, "output_tokens": 1}}})
		sse(w, obj{"type": "ping"})
		for i, b := range blocks {
			delta := func(d obj) { sse(w, obj{"type": "content_block_delta", "index": i, "delta": d}) }
			start := obj{}
			for k, v := range b {
				start[k] = v
			}
			switch b["type"] {
			case "text":
				start["text"] = ""
			case "tool_use":
				start["input"] = obj{}
			case "thinking":
				start["signature"] = ""
			}
			sse(w, obj{"type": "content_block_start", "index": i, "content_block": start})
			switch b["type"] {
			case "text":
				for _, r := range b["text"].(string) {
					delta(obj{"type": "text_delta", "text": string(r)})
				}
			case "tool_use":
				in, _ := json.Marshal(b["input"])
				delta(obj{"type": "input_json_delta", "partial_json": string(in[:len(in)/2])})
				delta(obj{"type": "input_json_delta", "partial_json": string(in[len(in)/2:])})
			case "thinking":
				delta(obj{"type": "thinking_delta", "thinking": ""})
				delta(obj{"type": "signature_delta", "signature": b["signature"]})
			}
			sse(w, obj{"type": "content_block_stop", "index": i})
		}
		sse(w, obj{"type": "message_delta", "delta": obj{"stop_reason": stop, "stop_details": nil}, "usage": obj{"output_tokens": 7}})
		sse(w, obj{"type": "message_stop"})
	}
}

func fails(status int, message string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "0")
		w.WriteHeader(status)
		fmt.Fprintf(w, `{"type":"error","error":{"type":"x","message":%q}}`, message)
	}
}

// newAIServer starts a server that talks to the fake, and logs in.
func newAIServer(t *testing.T, f *fakeClaude) (s *server, cookie string) {
	s = newServer(t, "ANTHROPIC_BASE_URL="+f.URL)
	cookie = s.session(firstUser, testPassword)
	wantStatus(t, s.do("PUT", s.admin+"/api/ai/settings", `{"key":" sk-test-key "}`, cookie), 200)
	return s, cookie
}

// chat sends a message and returns what came back as "kind: text" lines, without the final "done".
func (s *server) chat(cookie, message string) string {
	s.t.Helper()
	b, _ := json.Marshal(obj{"message": message})
	r := s.do("POST", s.admin+"/api/ai/chat", string(b), cookie)
	wantStatus(s.t, r, 200)
	var out []string
	last := ""
	for _, part := range strings.Split(r.body, "\n\n") {
		data, ok := strings.CutPrefix(part, "data: ")
		if !ok {
			continue
		}
		var l chatLine
		if err := json.Unmarshal([]byte(data), &l); err != nil {
			s.t.Fatal(err)
		}
		if l.Kind == "ai" && last == "ai" {
			out[len(out)-1] += l.Text
		} else if l.Kind != "done" {
			out = append(out, l.Kind+": "+l.Text)
		}
		last = l.Kind
	}
	return strings.Join(out, "\n")
}

func TestChatEditsTheDraft(t *testing.T) {
	f := newFakeClaude(t,
		says("tool_use", obj{"type": "thinking", "thinking": "", "signature": "signed"}, say("Let me look."),
			call("c1", "list_files", obj{}), call("c2", "read_file", obj{"path": "index.html"})),
		says("tool_use", call("c3", "edit_file", obj{"path": "index.html", "old_text": "old", "new_text": "new \"quoted\" ü"}),
			call("c4", "edit_file", obj{"path": "index.html", "old_text": "absent", "new_text": ""}),
			call("c5", "write_file", obj{"path": "../evil", "content": "x"})),
		says("end_turn", say("Changed the title.")),
		says("end_turn", say("You are welcome.")))
	s, cookie := newAIServer(t, f)
	s.write("index.html", "<h1>old</h1>\r\n")
	want := `ai: Let me look.
tool: List files
tool: Read index.html
tool: Edit index.html
tool: Edit index.html: old_text is not in the file, read it again
tool: Write ../evil: path escapes site root
ai: Changed the title.`
	if got := s.chat(cookie, "Change the title"); got != want {
		t.Errorf("chat:\n%s\nwant:\n%s", got, want)
	}
	s.wantDraft("edit index.html")
	s.wantFile("index.html", "<h1>old</h1>\r\n")
	wantStatus(t, s.accept(s.draft().Rev), 200)
	s.wantFile("index.html", "<h1>new \"quoted\" ü</h1>\r\n")

	s.chat(cookie, "Thanks")
	if h := f.headers[0]; h.Get("x-api-key") != "sk-test-key" || h.Get("anthropic-version") != llm.ClaudeVersion {
		t.Errorf("headers = %v", h)
	}
	if f.requests[0].Model != llm.ClaudeDefaultModel || f.requests[0].System == "" {
		t.Errorf("request = %+v", f.requests[0])
	}
	m := f.requests[3].Messages
	var roles []string
	for _, x := range m {
		roles = append(roles, x.Role)
	}
	if got := strings.Join(roles, " "); got != "user assistant user assistant user assistant user" {
		t.Fatalf("roles = %s", got)
	}
	// The reply goes back complete, with the signature of the thinking.
	if b := m[1].Content; len(b) != 4 || b[0]["signature"] != "signed" || b[1]["text"] != "Let me look." || b[3]["input"].(obj)["path"] != "index.html" {
		t.Errorf("reply sent back = %v", b)
	}
	if b := m[2].Content; len(b) != 2 || b[0]["tool_use_id"] != "c1" || b[0]["content"] != "index.html\t14\n" || b[1]["content"] != "<h1>old</h1>\r\n" {
		t.Errorf("results = %v", b)
	}
	if b := m[4].Content; len(b) != 3 || b[0]["is_error"] != false || b[1]["is_error"] != true || b[2]["is_error"] != true {
		t.Errorf("results = %v", b)
	}
	if text := m[6].Content[0]["text"].(string); !strings.Contains(text, "accepted the pending changes") || !strings.HasSuffix(text, "Thanks") {
		t.Errorf("last message = %q", text)
	}

	var c struct {
		Lines []chatLine
		Busy  bool
	}
	decode(t, s.do("GET", s.admin+"/api/ai/chat", "", cookie), &c)
	if c.Busy || len(c.Lines) != 10 || c.Lines[0] != (chatLine{"user", "Change the title", "admin"}) || c.Lines[9].Text != "You are welcome." {
		t.Errorf("chat = %+v", c)
	}
	wantStatus(t, s.do("DELETE", s.admin+"/api/ai/chat", "", cookie), 200)
	decode(t, s.do("GET", s.admin+"/api/ai/chat", "", cookie), &c)
	if len(c.Lines) != 0 {
		t.Errorf("chat after deleting = %+v", c)
	}
}

func TestChatErrors(t *testing.T) {
	cut := func(w http.ResponseWriter, _ *http.Request) {
		sse(w, obj{"type": "content_block_start", "index": 0, "content_block": say("")})
	}
	f := newFakeClaude(t,
		fails(529, "Overloaded"), says("end_turn", say("ok")), // tries again
		fails(401, "invalid x-api-key"),
		fails(400, "no such model"),
		cut,
		says("max_tokens", call("c1", "delete_file", obj{"path": "a.txt"})),
		says("refusal"),
		says("end_turn", say("fine")))
	s, cookie := newAIServer(t, f)
	s.write("a.txt", "a")
	for _, c := range []struct{ message, want string }{
		{"m1", "ai: ok"},
		{"m2", "error: Claude does not accept the API key, check it in Settings"},
		{"m3", "error: Claude: no such model"},
		{"m4", "error: the connection to the AI was cut off, try again"},
		{"m5", "error: the answer got too long and was cut off. Ask for smaller steps"},
		{"m6 declined", "error: Claude declined this request."},
		{"m7", "ai: fine"},
	} {
		if got := s.chat(cookie, c.message); got != c.want {
			t.Errorf("%s: got %q, want %q", c.message, got, c.want)
		}
	}
	s.wantDraft("") // a tool call that was cut off did not run
	m := f.requests[len(f.requests)-1].Messages
	if len(m) != 3 || m[2].Content[0]["text"] != "m2\n\nm3\n\nm4\n\nm5\n\nm7" {
		t.Errorf("messages = %+v; want the unanswered ones joined, without the declined one", m)
	}
}

func TestChatFallbackModel(t *testing.T) {
	f := newFakeClaude(t,
		says("tool_use", obj{"type": "thinking", "thinking": "", "signature": "first"}, say("Hm."),
			obj{"type": "fallback", "from": obj{"model": "a"}, "to": obj{"model": "b"}},
			obj{"type": "thinking", "thinking": "", "signature": "second"}, call("c1", "list_files", obj{})),
		says("end_turn", say("done")))
	s, cookie := newAIServer(t, f)
	s.chat(cookie, "hi")
	var kinds []string
	for _, b := range f.requests[1].Messages[1].Content {
		kinds = append(kinds, b["type"].(string))
	}
	if got := strings.Join(kinds, " "); got != "text fallback thinking tool_use" {
		t.Errorf("sent back: %s", got)
	}
}

func TestChatStop(t *testing.T) {
	started := make(chan struct{})
	f := newFakeClaude(t,
		func(w http.ResponseWriter, r *http.Request) {
			sse(w, obj{"type": "ping"})
			close(started)
			<-r.Context().Done()
		},
		says("end_turn", say("hello again")))
	s, cookie := newAIServer(t, f)
	s.edit("a.txt", "x")
	rev := s.draft().Rev
	got := make(chan string)
	go func() { got <- s.chat(cookie, "one") }()
	<-started
	wantStatus(t, s.do("POST", s.admin+"/api/ai/chat", `{"message":"two"}`, cookie), 409)
	wantStatus(t, s.do("DELETE", s.admin+"/api/ai/chat", "", cookie), 409)
	wantStatus(t, s.api("POST", "/api/ai/reset", ""), 409)
	wantStatus(t, s.accept(rev), 409)
	wantStatus(t, s.do("POST", s.admin+"/api/ai/chat/stop", "", cookie), 200)
	select {
	case g := <-got:
		if g != "error: Stopped." {
			t.Errorf("chat = %q", g)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the AI did not stop")
	}
	if g := s.chat(cookie, "three"); g != "ai: hello again" {
		t.Errorf("chat = %q", g)
	}
}

func TestAISettings(t *testing.T) {
	elsewhere := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("the key went to another host: %v", r.Header)
	}))
	defer elsewhere.Close()
	f := newFakeClaude(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL, http.StatusTemporaryRedirect)
	})
	s, cookie := newAIServer(t, f)
	settings := s.admin + "/api/ai/settings"
	if r := s.do("GET", settings, "", cookie); !strings.Contains(r.body, `"claude":{"defaultModel":"claude-opus-5-6","keySet":true,"model":"claude-opus-5-6"}`) || strings.Contains(r.body, "sk-test") {
		t.Errorf("settings = %s", r.body)
	}
	if info, err := os.Stat(filepath.Join(s.root, "data", "ai", "settings.json")); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("settings file: %v, %v", info, err)
	}
	if got := s.chat(cookie, "hi"); got != "error: Claude answered with HTTP 307" {
		t.Errorf("chat = %q", got)
	}
	for _, body := range []string{`{"key":"two words"}`, `{"key":5}`, `{"model":"a b"}`, `{"provider":"other"}`,
		`{"provider":"ollama","url":"ftp://x"}`, `{"provider":"ollama","url":"http://u:p@x"}`, `{"provider":"ollama","context":5}`} {
		wantStatus(t, s.do("PUT", settings, body, cookie), 400)
	}
	// Changing the model keeps the key; resetting the draft keeps both.
	wantStatus(t, s.do("PUT", settings, `{"model":"claude-haiku-5-5"}`, cookie), 200)
	s.ok("POST", "/api/ai/reset", "")
	if r := s.do("GET", settings, "", cookie); !strings.Contains(r.body, `"keySet":true,"model":"claude-haiku-5-5"`) {
		t.Errorf("settings = %s", r.body)
	}
	for _, c := range []struct{ method, path string }{{"GET", "settings"}, {"PUT", "settings"}, {"GET", "chat"}, {"POST", "chat"}, {"POST", "chat/stop"}} {
		wantStatus(t, s.api(c.method, "/api/ai/"+c.path, `{"message":"hi"}`), 403) // a token
	}
	wantStatus(t, s.do("PUT", settings, `{"key":""}`, cookie), 200)
	wantStatus(t, s.do("POST", s.admin+"/api/ai/chat", `{"message":"hi"}`, cookie), 409)
	wantStatus(t, s.do("POST", s.admin+"/api/ai/chat", `{"message":" "}`, cookie), 400)
}

func TestExcerpt(t *testing.T) {
	line := strings.Repeat("x", 999) + "\n"
	text := strings.Repeat(line, 250)
	got, err := excerpt(text, 1, llm.MaxRead)
	if err != nil || !strings.HasSuffix(got, "(cut off; the file has 250 lines, continue with first_line 103)") {
		t.Errorf("ends with %q, %v", got[max(0, len(got)-100):], err)
	}
	if got, err := excerpt(text, 249, llm.MaxRead); err != nil || got != line+line {
		t.Errorf("last lines: %d bytes, %v", len(got), err)
	}
	if _, err := excerpt(text, 251, llm.MaxRead); err == nil {
		t.Error("no error past the end")
	}
	if got, _ := excerpt(strings.Repeat("ü", llm.MaxRead), 1, llm.MaxRead); !strings.Contains(got, "line 1 is too long") || !isText([]byte(got)) {
		t.Error("a huge line is not cut properly")
	}
}

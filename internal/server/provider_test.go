package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Lukasye/serverchen/internal/llm"
)

// fakeAI answers each request with the next reply, and records the path, the key and the messages it was sent.
type fakeAI struct {
	*httptest.Server
	paths, keys []string
	bodies      []obj
}

func newFakeAI(t *testing.T, replies ...string) *fakeAI {
	f := &fakeAI{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var body obj
		json.Unmarshal(b, &body)
		f.paths, f.keys, f.bodies = append(f.paths, r.URL.Path), append(f.keys, r.Header.Get("Authorization")), append(f.bodies, body)
		if len(f.bodies) > len(replies) {
			w.WriteHeader(400)
			fmt.Fprint(w, `[{"error":{"code":400,"message":"no more replies"}}]`)
			return
		}
		fmt.Fprint(w, replies[len(f.bodies)-1])
	}))
	t.Cleanup(f.Close)
	return f
}

// sent is message n of request r as JSON, without what is random.
func (f *fakeAI) sent(r, n int) string {
	b, _ := json.Marshal(f.bodies[r]["messages"].([]any)[n])
	return string(b)
}

func TestGemini(t *testing.T) {
	f := newFakeAI(t,
		// The first call comes in pieces, the second reuses its index. The signature must go back.
		`data: {"choices":[{"delta":{"role":"assistant","content":"Look"}}]}

data: {"choices":[{"delta":{"content":"ing.","tool_calls":[{"index":0,"id":"c1","type":"function","extra_content":{"google":{"thought_signature":"signed"}},"function":{"name":"write_file","arguments":"{\"path\":\"a.txt\","}}]}}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"content\":\"new\"}"}}]}}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c2","function":{"name":"read_file","arguments":"{\"path\":\"none.txt\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":12,"completion_tokens":3}}

data: [DONE]

`,
		"data: {\"choices\":[{\"delta\":{\"content\":\"Done.\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n",
		"data: {\"choices\":[{\"delta\":{\"content\":\"Hal\"}}]}\n\n",
		"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"content_filter\"}]}\n\ndata: [DONE]\n\n")
	s := newServer(t, "GEMINI_BASE_URL="+f.URL+"/v1beta/openai/")
	cookie := s.session(firstUser, testPassword)
	settings := s.admin + "/api/ai/settings"
	wantStatus(t, s.do("PUT", settings, `{"provider":"gemini"}`, cookie), 200)
	wantStatus(t, s.do("POST", s.admin+"/api/ai/chat", `{"message":"hi"}`, cookie), 409)
	wantStatus(t, s.do("PUT", settings, `{"provider":"gemini","key":"g-key"}`, cookie), 200)

	got := s.chat(cookie, "Write a.txt")
	if !strings.HasPrefix(got, "ai: Looking.\ntool: Write a.txt\ntool: Read none.txt: ") || !strings.HasSuffix(got, "\nai: Done.") {
		t.Errorf("chat:\n%s", got)
	}
	s.wantDraft("create a.txt")
	if f.paths[0] != "/v1beta/openai/chat/completions" || f.keys[0] != "Bearer g-key" || f.bodies[0]["model"] != llm.GeminiDefaultModel {
		t.Errorf("request: %s, %s, %v", f.paths[0], f.keys[0], f.bodies[0]["model"])
	}
	if m := f.sent(1, 2); !strings.Contains(m, `"thought_signature":"signed"`) || !strings.Contains(m, `"content":"Looking."`) ||
		!strings.Contains(m, `{"arguments":"{\"path\":\"a.txt\",\"content\":\"new\"}","name":"write_file"}`) {
		t.Errorf("reply sent back = %s", m)
	}
	if a, b := f.sent(1, 3), f.sent(1, 4); !strings.Contains(a, `"tool_call_id":"c1"`) || !strings.Contains(b, `"content":"Error: `) {
		t.Errorf("results = %s, %s", a, b)
	}
	for _, want := range []string{
		"ai: Hal\nerror: the connection to the AI was cut off, try again",
		"error: The AI declined this request.",
		"error: Gemini: no more replies",
	} {
		if got := s.chat(cookie, "more"); got != want {
			t.Errorf("chat = %q, want %q", got, want)
		}
	}
}

func TestOllama(t *testing.T) {
	f := newFakeAI(t,
		`{"message":{"role":"assistant","content":"","thinking":"Hm"},"done":false}
{"message":{"role":"assistant","content":"","tool_calls":[{"id":"c1","function":{"index":0,"name":"write_file","arguments":{"path":"a.txt","content":"new"}}}]},"done":false}
{"message":{"role":"assistant","content":""},"done":true,"done_reason":"stop","prompt_eval_count":9,"eval_count":2}
`,
		`{"message":{"role":"assistant","content":"Do"},"done":false}
{"message":{"role":"assistant","content":"ne."},"done":false}
{"message":{"role":"assistant","content":""},"done":true,"done_reason":"stop"}
`,
		`{"message":{"role":"assistant","content":""},"done":true,"done_reason":"length"}`,
		`{"error":"request (9716 tokens) exceeds the available context size (4096 tokens), try increasing it"}`,
		`{"error":"the model crashed"}`,
		`{"message":{"role":"assistant","content":"Hal"},"done":false}`)
	s := newServer(t)
	cookie := s.session(firstUser, testPassword)
	settings := s.admin + "/api/ai/settings"
	wantStatus(t, s.do("PUT", settings, fmt.Sprintf(`{"provider":"ollama","url":"%s/"}`, f.URL), cookie), 200)
	wantStatus(t, s.do("POST", s.admin+"/api/ai/chat", `{"message":"hi"}`, cookie), 409) // no model yet
	wantStatus(t, s.do("PUT", settings, `{"model":"gemma4","context":16384}`, cookie), 200)

	if got := s.chat(cookie, "Write a.txt"); got != "tool: Write a.txt\nai: Done." {
		t.Errorf("chat:\n%s", got)
	}
	s.wantDraft("create a.txt")
	if f.paths[0] != "/api/chat" || f.bodies[0]["truncate"] != false || f.bodies[0]["options"].(obj)["num_ctx"] != 16384.0 {
		t.Errorf("request: %s, %v", f.paths[0], f.bodies[0]["options"])
	}
	if m := f.sent(1, 2); !strings.Contains(m, `"thinking":"Hm"`) || !strings.Contains(m, `"arguments":{"content":"new","path":"a.txt"}`) {
		t.Errorf("reply sent back = %s", m)
	}
	if m := f.sent(1, 3); !strings.Contains(m, `"tool_name":"write_file"`) || !strings.Contains(m, `"role":"tool"`) {
		t.Errorf("result = %s", m)
	}
	for _, want := range []string{
		"error: the context of the model is full. Start a new chat, or raise the context size in Settings",
		"error: the context of the model is full. Start a new chat, or raise the context size in Settings",
		"error: Ollama: the model crashed",
		"ai: Hal\nerror: the connection to the AI was cut off, try again",
	} {
		if got := s.chat(cookie, "more"); got != want {
			t.Errorf("chat = %q, want %q", got, want)
		}
	}
	// Another provider cannot read this chat.
	wantStatus(t, s.do("PUT", settings, `{"provider":"claude"}`, cookie), 200)
	var c struct{ Lines []chatLine }
	decode(t, s.do("GET", s.admin+"/api/ai/chat", "", cookie), &c)
	if len(c.Lines) != 0 {
		t.Errorf("chat after switching = %+v", c.Lines)
	}
}

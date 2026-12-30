// Package llm talks to AI providers over plain HTTP, because serverchen uses no third-party modules.
package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"
)

// Model is an AI provider with its settings.
type Model interface {
	// Step sends the chat and returns the next reply; onText gets its text as it arrives.
	Step(ctx context.Context, chat Chat, onText func(string)) (*Reply, error)
	// ReadLimit is how many bytes of a file one tool result may hold.
	ReadLimit() int
}

// MaxRead is the largest ReadLimit in bytes.
const MaxRead = 100 << 10

// Chat is what the AI is asked to continue. Turns may only ever be appended to.
type Chat struct {
	System string
	Tools  []Tool
	Turns  []Turn
}

// Tool is something that the AI can ask for.
type Tool struct {
	Name, About string
	Params      []Param
}

// Param is a parameter of a Tool. Kind is a type of JSON Schema.
type Param struct {
	Name, Kind, About string
	Optional          bool
}

// Turn is one side's part of a chat. Either Reply is set, or it is the user's turn.
type Turn struct {
	Text    string   // from the user
	Results []Result // answers to the calls of the reply before
	Reply   *Reply   // from the AI
}

// Reply is one answer of the AI.
type Reply struct {
	Raw     []json.RawMessage // in the provider's own format, to send back
	Calls   []Call
	In, Out int // tokens
}

// Call is the AI's request to use a tool.
type Call struct {
	ID, Name string
	Input    json.RawMessage
}

// Result answers a Call.
type Result struct {
	ID, Name, Text string
	Failed         bool
}

// plain is the result for providers without a flag for errors.
func (r Result) plain() string {
	if r.Failed {
		return "Error: " + r.Text
	}
	return r.Text
}

// Refusal is the error for a request that the AI declines. Sending it again would not help.
type Refusal struct{ msg string }

func (r *Refusal) Error() string { return r.msg }

var (
	errCutOff  = errors.New("the connection to the AI was cut off, try again")
	errStrange = errors.New("the AI sent an answer that serverchen does not understand")
	errTooLong = errors.New("the answer got too long and was cut off. Ask for smaller steps")
)

// schema describes the tool's parameters as JSON Schema.
func (t Tool) schema() map[string]any {
	props := map[string]any{}
	required := []string{}
	for _, p := range t.Params {
		props[p.Name] = map[string]any{"type": p.Kind, "description": p.About}
		if !p.Optional {
			required = append(required, p.Name)
		}
	}
	return map[string]any{"type": "object", "properties": props, "required": required}
}

// functions describes the tools the way OpenAI's API does, which others have copied.
func functions(tools []Tool) []map[string]any {
	var out []map[string]any
	for _, t := range tools {
		out = append(out, map[string]any{"type": "function", "function": map[string]any{
			"name": t.Name, "description": t.About, "parameters": t.schema()}})
	}
	return out
}

// aiClient never follows redirects: they would carry the API key to another host.
var aiClient = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// aiRequest is a request with a streamed answer.
type aiRequest struct {
	name, url string
	header    map[string]string
	idle      time.Duration // give up when nothing at all arrives for this long
	read      func(*bufio.Reader) (*Reply, error)
}

// alive calls tick whenever something arrives.
type alive struct {
	io.Reader
	tick func()
}

func (a alive) Read(p []byte) (int, error) {
	n, err := a.Reader.Read(p)
	a.tick()
	return n, err
}

func (q aiRequest) do(ctx context.Context, body []byte) (*Reply, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	idle := time.AfterFunc(q.idle, func() { cancel(errors.New(q.name + " did not answer in time")) })
	defer idle.Stop()
	res, err := q.post(ctx, body)
	if err == nil {
		defer res.Body.Close()
		var r *Reply
		if r, err = q.read(bufio.NewReader(alive{res.Body, func() { idle.Reset(q.idle) }})); err == nil {
			return r, nil
		}
	}
	if cause := context.Cause(ctx); cause != nil {
		return nil, cause
	}
	return nil, err
}

// post sends the request, and again if the provider is busy. It returns only a successful response.
func (q aiRequest) post(ctx context.Context, body []byte) (*http.Response, error) {
	for try := 0; ; try++ {
		req, err := http.NewRequestWithContext(ctx, "POST", q.url, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		for k, v := range q.header {
			req.Header.Set(k, v)
		}
		res, err := aiClient.Do(req)
		if err == nil && res.StatusCode == 200 {
			return res, nil
		}
		wait, retry := time.Duration(1+3*try)*time.Second, true
		if err != nil {
			err = fmt.Errorf("cannot reach %s: %w", q.name, err)
		} else {
			b, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
			res.Body.Close()
			err = q.explain(res.StatusCode, b)
			if s, aerr := strconv.Atoi(res.Header.Get("Retry-After")); aerr == nil {
				wait = time.Duration(s) * time.Second
			}
			retry = (res.StatusCode == 429 || res.StatusCode >= 500) && wait <= 20*time.Second
		}
		if !retry || try == 2 {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(wait):
		}
	}
}

func (q aiRequest) explain(status int, body []byte) error {
	if status == 401 {
		return errors.New(q.name + " does not accept the API key, check it in Settings")
	}
	if msg := errorMessage(body); msg != "" {
		return errors.New(q.name + ": " + msg)
	}
	return fmt.Errorf("%s answered with HTTP %d", q.name, status)
}

// errorMessage finds the message in {"error": {"message": "..."}}, {"error": "..."} or a list of these.
func errorMessage(body []byte) string {
	var list []json.RawMessage
	if json.Unmarshal(body, &list) == nil && len(list) > 0 {
		body = list[0]
	}
	var outer struct{ Error json.RawMessage }
	json.Unmarshal(body, &outer)
	var text string
	if json.Unmarshal(outer.Error, &text) == nil {
		return text
	}
	var inner struct{ Message string }
	json.Unmarshal(outer.Error, &inner)
	return inner.Message
}

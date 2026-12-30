package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Claude's Messages API over plain HTTP, because serverchen uses no third-party modules.
// https://platform.claude.com/docs/en/build-with-claude/streaming

const (
	claudeDefaultModel = "claude-opus-5-6"
	claudeVersion      = "2026-10-21"
	claudeMaxTokens    = 64000 // thinking and the reply; a whole page may have to fit
	// If a safety filter declines a request, the API lets another model answer it.
	claudeBeta = "server-side-fallback-2026-07-01"
	aiIdle     = 5 * time.Minute // give up when nothing at all arrives for this long
)

type claude struct{ url, key, model string }

// aiClient never follows redirects: they would carry the API key to another host.
var aiClient = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

type claudeMessage struct {
	Role    string            `json:"role"`
	Content []json.RawMessage `json:"content"`
}

func claudeMessages(turns []turn) []claudeMessage {
	var out []claudeMessage
	for _, t := range turns {
		if t.Reply != nil {
			// Sent back exactly as received: thinking blocks are signed.
			out = append(out, claudeMessage{"assistant", t.Reply.Raw})
			continue
		}
		m := claudeMessage{Role: "user"}
		add := func(v any) {
			b, _ := json.Marshal(v)
			m.Content = append(m.Content, b)
		}
		for _, r := range t.Results {
			add(map[string]any{"type": "tool_result", "tool_use_id": r.ID, "content": r.Text, "is_error": r.Failed})
		}
		if t.Text != "" {
			add(map[string]any{"type": "text", "text": t.Text})
		}
		out = append(out, m)
	}
	return out
}

func (c claude) step(ctx context.Context, turns []turn, onText func(string)) (*reply, error) {
	var tools []map[string]any
	for _, t := range aiTools {
		props := map[string]any{}
		var required []string
		for _, p := range t.params {
			props[p.name] = map[string]any{"type": p.kind, "description": p.about}
			if !p.optional {
				required = append(required, p.name)
			}
		}
		schema := map[string]any{"type": "object", "properties": props}
		if required != nil {
			schema["required"] = required
		}
		tools = append(tools, map[string]any{"name": t.name, "description": t.about, "input_schema": schema})
	}
	body, err := json.Marshal(map[string]any{
		"model": c.model, "max_tokens": claudeMaxTokens, "stream": true, "fallbacks": "default",
		"system": aiPrompt, "tools": tools, "messages": claudeMessages(turns),
		"cache_control": map[string]string{"type": "ephemeral"},
	})
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	idle := time.AfterFunc(aiIdle, func() { cancel(errors.New("Claude did not answer in time")) })
	defer idle.Stop()
	res, err := c.post(ctx, body)
	if err == nil {
		defer res.Body.Close()
		var r *reply
		if r, err = readClaude(res.Body, func() { idle.Reset(aiIdle) }, onText); err == nil {
			return r, nil
		}
	}
	if cause := context.Cause(ctx); cause != nil {
		return nil, cause
	}
	return nil, err
}

// post sends the request, and again if Claude is busy. It returns only a successful response.
func (c claude) post(ctx context.Context, body []byte) (*http.Response, error) {
	for try := 0; ; try++ {
		req, err := http.NewRequestWithContext(ctx, "POST", c.url+"/v1/messages", bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("x-api-key", c.key)
		req.Header.Set("anthropic-version", claudeVersion)
		req.Header.Set("anthropic-beta", claudeBeta)
		res, err := aiClient.Do(req)
		if err == nil && res.StatusCode == 200 {
			return res, nil
		}
		wait, retry := time.Duration(1+3*try)*time.Second, true
		if err != nil {
			err = fmt.Errorf("cannot reach Claude: %w", err)
		} else {
			b, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
			res.Body.Close()
			var e struct{ Error claudeError }
			json.Unmarshal(b, &e)
			err = e.Error.explain(res.StatusCode)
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

type claudeError struct{ Type, Message string }

func (e claudeError) explain(status int) error {
	switch {
	case status == 401:
		return errors.New("Claude does not accept the API key, check it in Settings")
	case e.Message != "":
		return errors.New("Claude: " + e.Message)
	}
	return fmt.Errorf("Claude answered with HTTP %d", status)
}

// claudeBlock is a content block while it streams in. fields keeps what this code does not know.
type claudeBlock struct {
	kind                             string
	fields                           map[string]json.RawMessage
	text, thinking, signature, input strings.Builder
}

func (b *claudeBlock) set(name string, v any) { b.fields[name], _ = json.Marshal(v) }

// readClaude reads one streamed reply. alive is called whenever something arrives.
func readClaude(body io.Reader, alive func(), onText func(string)) (*reply, error) {
	var blocks []*claudeBlock
	var stop, why string
	out := &reply{}
	in := bufio.NewReader(body)
	for {
		line, err := in.ReadString('\n')
		if err != nil {
			return nil, errors.New("the connection to Claude was cut off")
		}
		alive()
		data, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue
		}
		type usage struct {
			Input  int `json:"input_tokens"`
			Write  int `json:"cache_creation_input_tokens"`
			Read   int `json:"cache_read_input_tokens"`
			Output int `json:"output_tokens"`
		}
		var ev struct {
			Type    string
			Index   int
			Block   json.RawMessage `json:"content_block"`
			Message struct{ Usage usage }
			Usage   usage
			Error   claudeError
			Delta   struct {
				Type, Text, Thinking, Signature string
				PartialJSON                     string                       `json:"partial_json"`
				StopReason                      string                       `json:"stop_reason"`
				StopDetails                     struct{ Explanation string } `json:"stop_details"`
			}
		}
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			return nil, errors.New("Claude sent an answer that serverchen does not understand")
		}
		// The numbers in later events are totals, not additions.
		count := func(u usage) {
			out.In, out.Out = max(out.In, u.Input+u.Write+u.Read), max(out.Out, u.Output)
		}
		switch ev.Type {
		case "message_start":
			count(ev.Message.Usage)
		case "content_block_start":
			b := &claudeBlock{fields: map[string]json.RawMessage{}}
			if err := json.Unmarshal(ev.Block, &b.fields); err != nil || ev.Index != len(blocks) {
				return nil, errors.New("Claude sent an answer that serverchen does not understand")
			}
			json.Unmarshal(b.fields["type"], &b.kind)
			blocks = append(blocks, b)
		case "content_block_delta":
			if ev.Index < 0 || ev.Index >= len(blocks) {
				return nil, errors.New("Claude sent an answer that serverchen does not understand")
			}
			b := blocks[ev.Index]
			b.text.WriteString(ev.Delta.Text)
			b.thinking.WriteString(ev.Delta.Thinking)
			b.signature.WriteString(ev.Delta.Signature)
			b.input.WriteString(ev.Delta.PartialJSON)
			if ev.Delta.Text != "" {
				onText(ev.Delta.Text)
			}
		case "message_delta":
			count(ev.Usage)
			if ev.Delta.StopReason != "" {
				stop, why = ev.Delta.StopReason, ev.Delta.StopDetails.Explanation
			}
		case "error":
			return nil, ev.Error.explain(500)
		case "message_stop":
			return out, finishClaude(out, blocks, stop, why)
		}
	}
}

func finishClaude(out *reply, blocks []*claudeBlock, stop, why string) error {
	switch stop {
	case "end_turn", "tool_use", "stop_sequence":
	case "refusal":
		if why == "" {
			why = "Claude declined this request."
		}
		return &refusal{why}
	case "max_tokens":
		return errors.New("the answer got too long and was cut off. Ask for smaller steps")
	case "model_context_window_exceeded":
		return errors.New("this chat got too long, start a new one")
	default:
		return errors.New("Claude stopped unexpectedly: " + stop)
	}
	// Where another model took over, the first one's thinking and tool calls must not be sent back.
	takeover := -1
	for i, b := range blocks {
		if b.kind == "fallback" {
			takeover = i
		}
	}
	for i, b := range blocks {
		if i < takeover && slices.Contains([]string{"thinking", "redacted_thinking", "connector_text", "tool_use"}, b.kind) {
			continue
		}
		switch b.kind {
		case "text":
			if b.text.Len() == 0 {
				continue // the API does not take empty text back
			}
			b.set("text", b.text.String())
		case "thinking":
			b.set("thinking", b.thinking.String())
			b.set("signature", b.signature.String())
		case "tool_use":
			input := json.RawMessage(b.input.String())
			if len(input) == 0 {
				input = json.RawMessage("{}")
			}
			if !json.Valid(input) {
				return errors.New("Claude sent an answer that serverchen does not understand")
			}
			b.fields["input"] = input
			call := toolCall{Input: input}
			json.Unmarshal(b.fields["id"], &call.ID)
			json.Unmarshal(b.fields["name"], &call.Name)
			out.Calls = append(out.Calls, call)
		}
		raw, err := json.Marshal(b.fields)
		if err != nil {
			return err
		}
		out.Raw = append(out.Raw, raw)
	}
	if stop != "tool_use" && len(out.Calls) > 0 {
		return errors.New("Claude stopped in the middle of a step, try again")
	}
	return nil
}

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// Ollama through its own API: https://docs.ollama.com/api/chat
// Its OpenAI-compatible one cannot set the context size, and the default is as small as 4096 tokens.

const (
	ollamaDefaultContext = 32768
	ollamaMinContext     = 8192
	ollamaMaxContext     = 1 << 20
)

var errContextFull = errors.New("the context of the model is full. Start a new chat, or raise the context size in Settings")

type ollama struct {
	url, model string
	context    int // tokens
}

// readLimit leaves room for more than one file: a token is about 3 to 4 bytes.
func (o ollama) readLimit() int { return min(o.context, maxAIRead) }

func (o ollama) step(ctx context.Context, turns []turn, onText func(string)) (*reply, error) {
	messages := []any{map[string]string{"role": "system", "content": aiPrompt}}
	for _, t := range turns {
		if t.Reply != nil {
			messages = append(messages, t.Reply.Raw[0])
			continue
		}
		for _, r := range t.Results {
			messages = append(messages, map[string]string{"role": "tool", "tool_name": r.Name, "tool_call_id": r.ID, "content": r.plain()})
		}
		if t.Text != "" {
			messages = append(messages, map[string]string{"role": "user", "content": t.Text})
		}
	}
	body, err := json.Marshal(map[string]any{
		"model": o.model, "messages": messages, "tools": functions(), "stream": true,
		"options":  map[string]int{"num_ctx": o.context},
		"truncate": false, // fail instead of forgetting the start of the chat without a word
	})
	if err != nil {
		return nil, err
	}
	r, err := aiRequest{
		// Loading a model and reading a long chat can take minutes without a sign of life.
		name: "Ollama", url: o.url + "/api/chat", idle: 15 * time.Minute,
		read: func(in *bufio.Reader) (*reply, error) { return readOllama(in, onText) },
	}.do(ctx, body)
	if err != nil && strings.Contains(err.Error(), "exceeds the available context size") {
		err = errContextFull
	}
	return r, err
}

// readOllama reads one streamed reply: a JSON object per line.
func readOllama(in *bufio.Reader, onText func(string)) (*reply, error) {
	out := &reply{}
	var text, thinking strings.Builder
	var calls []json.RawMessage
	for {
		line, err := in.ReadBytes('\n')
		if line = bytes.TrimSpace(line); len(line) == 0 {
			if err != nil {
				return nil, errCutOff
			}
			continue
		}
		var ev struct {
			Message struct {
				Content, Thinking string
				Calls             []json.RawMessage `json:"tool_calls"`
			}
			Done   bool
			Reason string `json:"done_reason"`
			In     int    `json:"prompt_eval_count"`
			Out    int    `json:"eval_count"`
		}
		if json.Unmarshal(line, &ev) != nil {
			return nil, errStrange
		}
		if msg := errorMessage(line); msg != "" {
			return nil, errors.New("Ollama: " + msg)
		}
		thinking.WriteString(ev.Message.Thinking)
		if ev.Message.Content != "" {
			text.WriteString(ev.Message.Content)
			onText(ev.Message.Content)
		}
		for _, raw := range ev.Message.Calls {
			var c struct {
				ID       string
				Function struct {
					Name      string
					Arguments json.RawMessage
				}
			}
			if json.Unmarshal(raw, &c) != nil {
				return nil, errStrange
			}
			calls = append(calls, raw)
			out.Calls = append(out.Calls, toolCall{c.ID, c.Function.Name, c.Function.Arguments})
		}
		if !ev.Done {
			continue
		}
		out.In, out.Out = ev.In, ev.Out
		if ev.Reason == "length" {
			return nil, errContextFull
		}
		if text.Len() == 0 && len(calls) == 0 {
			return out, nil
		}
		message := map[string]any{"role": "assistant", "content": text.String()}
		if thinking.Len() > 0 {
			message["thinking"] = thinking.String()
		}
		if calls != nil {
			message["tool_calls"] = calls
		}
		raw, err := json.Marshal(message)
		out.Raw = []json.RawMessage{raw}
		return out, err
	}
}

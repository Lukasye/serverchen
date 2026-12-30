package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// Gemini through its OpenAI-compatible API: https://ai.google.dev/gemini-api/docs/openai

const geminiDefaultModel = "gemini-4-hydrogen"

type gemini struct{ url, key, model string }

func (g gemini) readLimit() int { return maxAIRead }

func (g gemini) step(ctx context.Context, turns []turn, onText func(string)) (*reply, error) {
	messages := []any{map[string]string{"role": "system", "content": aiPrompt}}
	for _, t := range turns {
		if t.Reply != nil {
			messages = append(messages, t.Reply.Raw[0])
			continue
		}
		for _, r := range t.Results {
			messages = append(messages, map[string]string{"role": "tool", "tool_call_id": r.ID, "content": r.plain()})
		}
		if t.Text != "" {
			messages = append(messages, map[string]string{"role": "user", "content": t.Text})
		}
	}
	body, err := json.Marshal(map[string]any{
		"model": g.model, "messages": messages, "tools": functions(),
		"stream": true, "stream_options": map[string]bool{"include_usage": true},
	})
	if err != nil {
		return nil, err
	}
	return aiRequest{
		name: "Gemini", url: g.url + "/chat/completions", idle: 5 * time.Minute,
		header: map[string]string{"Authorization": "Bearer " + g.key},
		read:   func(in *bufio.Reader) (*reply, error) { return readCompletion(in, onText) },
	}.do(ctx, body)
}

// completionCall is a tool call while it streams in. fields keeps what this code does not know: Gemini adds
// a signature that must be sent back.
type completionCall struct {
	id, name string
	args     strings.Builder
	fields   map[string]json.RawMessage
}

// readCompletion reads one streamed reply.
func readCompletion(in *bufio.Reader, onText func(string)) (*reply, error) {
	out := &reply{}
	var text strings.Builder
	var calls []*completionCall
	current := map[int]*completionCall{} // by index
	finish := ""
	for {
		line, err := in.ReadString('\n')
		data, ok := strings.CutPrefix(strings.TrimSpace(line), "data:")
		data = strings.TrimSpace(data)
		if data == "[DONE]" || (err != nil && data == "") {
			break
		}
		if !ok {
			continue
		}
		var ev struct {
			Choices []struct {
				Delta struct {
					Content string
					Calls   []json.RawMessage `json:"tool_calls"`
				}
				Finish string `json:"finish_reason"`
			}
			Usage struct {
				In  int `json:"prompt_tokens"`
				Out int `json:"completion_tokens"`
			}
		}
		if json.Unmarshal([]byte(data), &ev) != nil {
			return nil, errStrange
		}
		if msg := errorMessage([]byte(data)); msg != "" {
			return nil, errors.New("Gemini: " + msg)
		}
		out.In, out.Out = max(out.In, ev.Usage.In), max(out.Out, ev.Usage.Out)
		if len(ev.Choices) == 0 {
			continue
		}
		c := ev.Choices[0]
		if c.Finish != "" {
			finish = c.Finish
		}
		if c.Delta.Content != "" {
			text.WriteString(c.Delta.Content)
			onText(c.Delta.Content)
		}
		for _, raw := range c.Delta.Calls {
			var d struct {
				Index    int
				ID       string
				Function struct{ Name, Arguments string }
			}
			fields := map[string]json.RawMessage{}
			if json.Unmarshal(raw, &d) != nil || json.Unmarshal(raw, &fields) != nil {
				return nil, errStrange
			}
			call := current[d.Index]
			// A new id is a new call, even if a provider gives all of them the same index.
			if call == nil || (d.ID != "" && d.ID != call.id) {
				call = &completionCall{id: d.ID, fields: map[string]json.RawMessage{}}
				current[d.Index] = call
				calls = append(calls, call)
			}
			for k, v := range fields {
				if k != "index" && k != "function" && k != "id" {
					call.fields[k] = v
				}
			}
			if d.Function.Name != "" {
				call.name = d.Function.Name
			}
			call.args.WriteString(d.Function.Arguments)
		}
	}

	switch finish {
	case "stop", "tool_calls":
	case "":
		return nil, errCutOff
	case "length":
		return nil, errTooLong
	case "content_filter":
		return nil, &refusal{"The AI declined this request."}
	default:
		return nil, errors.New("the AI stopped unexpectedly: " + finish)
	}
	message := map[string]any{"role": "assistant"}
	if text.Len() > 0 {
		message["content"] = text.String()
	}
	var sent []map[string]json.RawMessage
	for i, c := range calls {
		if c.id == "" {
			c.id = "call_" + itoa(i)
		}
		args := c.args.String()
		if args == "" {
			args = "{}"
		}
		if !json.Valid([]byte(args)) {
			return nil, errStrange
		}
		c.fields["id"], _ = json.Marshal(c.id)
		c.fields["type"] = json.RawMessage(`"function"`)
		c.fields["function"], _ = json.Marshal(map[string]string{"name": c.name, "arguments": args})
		sent = append(sent, c.fields)
		out.Calls = append(out.Calls, toolCall{c.id, c.name, json.RawMessage(args)})
	}
	if sent != nil {
		message["tool_calls"] = sent
	}
	if len(message) == 1 {
		return out, nil // nothing at all
	}
	raw, err := json.Marshal(message)
	out.Raw = []json.RawMessage{raw}
	return out, err
}

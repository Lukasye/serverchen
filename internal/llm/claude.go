package llm

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
)

// Claude's Messages API over plain HTTP, because serverchen uses no third-party modules.
// https://platform.claude.com/docs/en/build-with-claude/streaming

const (
	ClaudeDefaultModel = "claude-opus-5-6"
	ClaudeVersion      = "2026-10-21"
	claudeMaxTokens    = 64000 // thinking and the reply; a whole page may have to fit
	// If a safety filter declines a request, the API lets another model answer it.
	claudeBeta = "server-side-fallback-2026-07-01"
)

// Claude is Anthropic's API.
type Claude struct{ URL, Key, Model string }

type claudeMessage struct {
	Role    string            `json:"role"`
	Content []json.RawMessage `json:"content"`
}

func claudeMessages(turns []Turn) []claudeMessage {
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

func (c Claude) Step(ctx context.Context, chat Chat, onText func(string)) (*Reply, error) {
	var tools []map[string]any
	for _, t := range chat.Tools {
		tools = append(tools, map[string]any{"name": t.Name, "description": t.About, "input_schema": t.schema()})
	}
	body, err := json.Marshal(map[string]any{
		"model": c.Model, "max_tokens": claudeMaxTokens, "stream": true, "fallbacks": "default",
		"system": chat.System, "tools": tools, "messages": claudeMessages(chat.Turns),
		"cache_control": map[string]string{"type": "ephemeral"},
	})
	if err != nil {
		return nil, err
	}

	return aiRequest{
		name: "Claude", url: c.URL + "/v1/messages", idle: 5 * time.Minute,
		header: map[string]string{"x-api-key": c.Key, "anthropic-version": ClaudeVersion, "anthropic-beta": claudeBeta},
		read:   func(in *bufio.Reader) (*Reply, error) { return readClaude(in, onText) },
	}.do(ctx, body)
}

func (c Claude) ReadLimit() int { return MaxRead }

// claudeBlock is a content block while it streams in. fields keeps what this code does not know.
type claudeBlock struct {
	kind                             string
	fields                           map[string]json.RawMessage
	text, thinking, signature, input strings.Builder
}

func (b *claudeBlock) set(name string, v any) { b.fields[name], _ = json.Marshal(v) }

// readClaude reads one streamed reply.
func readClaude(in *bufio.Reader, onText func(string)) (*Reply, error) {
	var blocks []*claudeBlock
	var stop, why string
	out := &Reply{}
	for {
		line, err := in.ReadString('\n')
		if err != nil {
			return nil, errCutOff
		}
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
			Error   struct{ Message string }
			Delta   struct {
				Type, Text, Thinking, Signature string
				PartialJSON                     string                       `json:"partial_json"`
				StopReason                      string                       `json:"stop_reason"`
				StopDetails                     struct{ Explanation string } `json:"stop_details"`
			}
		}
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			return nil, errStrange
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
				return nil, errStrange
			}
			json.Unmarshal(b.fields["type"], &b.kind)
			blocks = append(blocks, b)
		case "content_block_delta":
			if ev.Index < 0 || ev.Index >= len(blocks) {
				return nil, errStrange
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
			return nil, errors.New("Claude: " + ev.Error.Message)
		case "message_stop":
			return out, finishClaude(out, blocks, stop, why)
		}
	}
}

func finishClaude(out *Reply, blocks []*claudeBlock, stop, why string) error {
	switch stop {
	case "end_turn", "tool_use", "stop_sequence":
	case "refusal":
		if why == "" {
			why = "Claude declined this request."
		}
		return &Refusal{why}
	case "max_tokens":
		return errTooLong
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
				return errStrange
			}
			b.fields["input"] = input
			call := Call{Input: input}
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

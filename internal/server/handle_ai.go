package server

import (
	"io"
	"net/http"
	"strings"

	"github.com/Lukasye/serverchen/internal/llm"
)

func handleDraft(w http.ResponseWriter, _ *http.Request, _ *identity) error {
	if cfg.aiDir == "" {
		sendJSON(w, 200, map[string]any{"available": false})
		return nil
	}
	changes, rev, err := draftStatus()
	if err != nil {
		return err
	}
	canUndo := cfg.versionsDir != "" && getSettings().KeepVersions > 0
	sendJSON(w, 200, map[string]any{"available": true, "changes": changes, "rev": rev, "canUndo": canUndo})
	return nil
}

func handleDraftDiff(w http.ResponseWriter, r *http.Request, _ *identity) error {
	hunks, ok, err := draftDiff(r.URL.Query().Get("path"))
	if err != nil {
		return err
	}
	sendJSON(w, 200, map[string]any{"hunks": hunks, "text": ok})
	return nil
}

func handleDraftRead(w http.ResponseWriter, r *http.Request, _ *identity) error {
	b, err := draftRead(r.URL.Query().Get("path"))
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Write(b)
	return nil
}

func handleDraftWrite(w http.ResponseWriter, r *http.Request, who *identity) error {
	b, err := io.ReadAll(io.LimitReader(r.Body, maxDraftFile+1))
	if err != nil {
		return err
	}
	return sendOK(w, draftWrite(r.URL.Query().Get("path"), b, who.name))
}

func handleDraftDelete(w http.ResponseWriter, r *http.Request, who *identity) error {
	return sendOK(w, draftDelete(r.URL.Query().Get("path"), who.name))
}

// handleDraftReset drops one change, or all of them if the request has no path.
func handleDraftReset(w http.ResponseWriter, r *http.Request, _ *identity) error {
	if aiBusy() {
		return errAIBusy
	}
	q := r.URL.Query()
	if !q.Has("path") {
		if err := resetDraft(); err != nil {
			return err
		}
		noteForAI("The user dropped all pending changes, so the files are as on the live site again.")
		return sendOK(w, nil)
	}
	if err := discardChange(q.Get("path")); err != nil {
		return err
	}
	noteForAI("The user dropped the pending change to " + q.Get("path") + ".")
	return sendOK(w, nil)
}

// handleDraftAccept is for people only: accepting is a decision after a review.
func handleDraftAccept(w http.ResponseWriter, r *http.Request, who *identity) error {
	if aiBusy() {
		return errAIBusy
	}
	if err := acceptDraft(r.URL.Query().Get("rev"), who.name); err != nil {
		return err
	}
	noteForAI("The user accepted the pending changes, they are live now.")
	return sendOK(w, nil)
}

func handleOpenPreview(w http.ResponseWriter, _ *http.Request, who *identity) error {
	u, err := previewURL(who.session)
	return sendPrivate(w, map[string]string{"url": u}, err)
}

func handleAISettings(w http.ResponseWriter, _ *http.Request, _ *identity) error {
	s, err := loadAISettings()
	if err != nil {
		return err
	}
	// Never the keys themselves.
	hide := func(k keyModel, def string) map[string]any {
		return map[string]any{"keySet": k.Key != "", "model": k.Model, "defaultModel": def}
	}
	return sendPrivate(w, map[string]any{
		"provider": s.Provider, "ready": s.model() != nil,
		"claude": hide(s.Claude, llm.ClaudeDefaultModel), "gemini": hide(s.Gemini, llm.GeminiDefaultModel), "ollama": s.Ollama,
	}, nil)
}

func handleChangeAISettings(w http.ResponseWriter, r *http.Request, who *identity) error {
	in, err := readJSON(r)
	if err != nil {
		return err
	}
	if err := changeAISettings(in); err != nil {
		return err
	}
	return handleAISettings(w, r, who)
}

func handleChat(w http.ResponseWriter, _ *http.Request, _ *identity) error {
	chat.Lock()
	lines, busy := append([]chatLine{}, chat.lines...), chat.cancel != nil
	chat.Unlock()
	return sendPrivate(w, map[string]any{"lines": lines, "busy": busy}, nil)
}

func handleSendChat(w http.ResponseWriter, r *http.Request, who *identity) error {
	in, err := readJSONUpTo(r, maxMessage)
	if err != nil {
		return err
	}
	text := strings.TrimSpace(in.text("message"))
	if text == "" {
		return herr(400, "message required")
	}
	s, err := loadAISettings()
	if err != nil {
		return err
	}
	model := s.model()
	if model == nil {
		return herr(409, "set up the AI in Settings first")
	}
	return streamChat(w, r, model, who.name, text)
}

func handleStopChat(w http.ResponseWriter, _ *http.Request, _ *identity) error {
	stopChat()
	return sendOK(w, nil)
}

func handleNewChat(w http.ResponseWriter, _ *http.Request, _ *identity) error {
	return sendOK(w, newChat())
}

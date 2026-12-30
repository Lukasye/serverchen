package server

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/Lukasye/serverchen/internal/llm"
)

// aiSettings has the API keys, so it is not part of Settings, which the API returns to everyone logged in.
type aiSettings struct {
	Provider string   `json:"provider"` // claude | gemini | ollama
	Claude   keyModel `json:"claude"`
	Gemini   keyModel `json:"gemini"`
	Ollama   struct {
		URL     string `json:"url"`
		Model   string `json:"model"`
		Context int    `json:"context"`
	} `json:"ollama"`
}

type keyModel struct {
	Key   string `json:"key"`
	Model string `json:"model"`
}

var (
	aiSettingsMu sync.Mutex
	modelName    = regexp.MustCompile(`^[A-Za-z0-9._:/-]{1,100}$`)
	apiKey       = regexp.MustCompile(`^[!-~]{1,500}$`)
)

func aiSettingsFile() string { return filepath.Join(cfg.aiDir, "settings.json") }

func defaultAISettings() aiSettings {
	s := aiSettings{Provider: "claude"}
	s.Claude.Model, s.Gemini.Model = llm.ClaudeDefaultModel, llm.GeminiDefaultModel
	s.Ollama.URL, s.Ollama.Context = cfg.ollamaURL, llm.OllamaDefaultContext
	return s
}

func loadAISettings() (aiSettings, error) {
	s := defaultAISettings()
	b, err := os.ReadFile(aiSettingsFile())
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if json.Unmarshal(b, &s) != nil {
		s = defaultAISettings()
		log.Print("the AI settings are damaged, enter them again")
	}
	return s, nil
}

// model returns the chosen provider, or nil if something is missing to use it.
func (s aiSettings) model() llm.Model {
	switch {
	case s.Provider == "claude" && s.Claude.Key != "":
		return llm.Claude{URL: cfg.claudeURL, Key: s.Claude.Key, Model: s.Claude.Model}
	case s.Provider == "gemini" && s.Gemini.Key != "":
		return llm.Gemini{URL: cfg.geminiURL, Key: s.Gemini.Key, Model: s.Gemini.Model}
	case s.Provider == "ollama" && s.Ollama.Model != "":
		return llm.Ollama{URL: s.Ollama.URL, Model: s.Ollama.Model, Context: s.Ollama.Context}
	}
	return nil
}

// changeAISettings chooses "provider" and changes any of its "key" (empty removes it), "model", "url" and "context".
func changeAISettings(in object) error {
	aiSettingsMu.Lock()
	defer aiSettingsMu.Unlock()
	s, err := loadAISettings()
	if err != nil {
		return err
	}
	before := s.Provider
	if v, ok := in["provider"]; ok {
		s.Provider, _ = v.(string)
	}
	// text reads a setting; an empty one becomes def.
	text := func(name, def string, ok func(string) bool, to *string) error {
		v, given := in[name]
		if !given {
			return nil
		}
		t, isText := v.(string)
		if t = strings.TrimSpace(t); t == "" {
			t = def
		}
		if !isText || (t != "" && !ok(t)) {
			return herr(400, "that is not a valid "+name)
		}
		*to = t
		return nil
	}
	switch s.Provider {
	case "claude":
		err = errors.Join(text("key", "", apiKey.MatchString, &s.Claude.Key), text("model", llm.ClaudeDefaultModel, modelName.MatchString, &s.Claude.Model))
	case "gemini":
		err = errors.Join(text("key", "", apiKey.MatchString, &s.Gemini.Key), text("model", llm.GeminiDefaultModel, modelName.MatchString, &s.Gemini.Model))
	case "ollama":
		err = errors.Join(text("url", cfg.ollamaURL, webAddress, &s.Ollama.URL), text("model", "", modelName.MatchString, &s.Ollama.Model))
		s.Ollama.URL = strings.TrimRight(s.Ollama.URL, "/")
		if v, ok := in["context"]; ok && err == nil {
			s.Ollama.Context, err = intIn(v, llm.OllamaMinContext, llm.OllamaMaxContext, "context size")
		}
	default:
		err = herr(400, "unknown provider")
	}
	if err != nil {
		return err
	}
	if s.Provider != before {
		// Each provider has its own format for replies and cannot read another one's.
		if err := newChat(); err != nil {
			return err
		}
	}
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.aiDir, 0o700); err != nil {
		return err
	}
	return writeFileAtomic(aiSettingsFile(), b, 0o600)
}

func webAddress(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" && u.User == nil && u.RawQuery == "" && u.Fragment == ""
}

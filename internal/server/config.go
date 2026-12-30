package server

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// tmpPrefix marks in-progress files; they are hidden from listings and never served.
const tmpPrefix = ".sctmp-"

// examplePassword is the placeholder in .env.example. It is public, so it must never work.
const examplePassword = "change-me-min-8-chars"

type config struct {
	password       string // creates the first user; not used once USERS_FILE exists
	resetAdmin     bool   // set the first user's password to password again at start
	usersFile      string // empty: users live in memory only
	adminHost      string
	adminPort      int
	siteHost       string
	sitePort       int
	sitePublicPort int    // port the browser uses to reach the site; 0 = same as sitePort
	publicURL      string // optional public URL of the deployed site, for the Preview tab
	logRequests    bool   // one access-log line per request on stdout
	statsFile      string // empty: visit counters live in memory only
	settingsFile   string // empty: settings live in memory only
	versionsDir    string // empty: version history is unavailable
	aiDir          string // empty: AI editing is unavailable
	claudeURL      string // Claude's API
	geminiURL      string // Gemini's OpenAI-compatible API
	ollamaURL      string // suggested in the settings
	siteDir        string
	maxUpload      int64 // bytes: single upload / archive
	maxExtract     int64 // bytes: total after extraction
}

var cfg config

func getenv(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

func port(name string, def int) (int, error) {
	v := def
	if s := os.Getenv(name); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil {
			return 0, fmt.Errorf("%s must be 1-65535", name)
		}
		v = n
	}
	if v < 1 || v > 65535 {
		return 0, fmt.Errorf("%s must be 1-65535", name)
	}
	return v, nil
}

func megabytes(name string, def float64) (int64, error) {
	v := def
	if s := os.Getenv(name); s != "" {
		n, err := strconv.ParseFloat(s, 64)
		if err != nil || n <= 0 {
			return 0, fmt.Errorf("%s must be a positive number", name)
		}
		v = n
	}
	return int64(v * 1024 * 1024), nil
}

var truthy = regexp.MustCompile(`(?i)^(1|true|yes|on)$`)

func loadConfig() error {
	var err error
	c := config{
		password:     os.Getenv("ADMIN_PASSWORD"),
		resetAdmin:   truthy.MatchString(os.Getenv("RESET_ADMIN")),
		usersFile:    os.Getenv("USERS_FILE"),
		adminHost:    getenv("ADMIN_HOST", "127.0.0.1"),
		siteHost:     getenv("SITE_HOST", "0.0.0.0"),
		publicURL:    os.Getenv("SITE_PUBLIC_URL"),
		logRequests:  truthy.MatchString(os.Getenv("LOG_REQUESTS")),
		statsFile:    os.Getenv("STATS_FILE"),
		settingsFile: os.Getenv("SETTINGS_FILE"),
		versionsDir:  os.Getenv("VERSIONS_DIR"),
		claudeURL:    strings.TrimRight(getenv("ANTHROPIC_BASE_URL", "https://api.anthropic.com"), "/"),
		geminiURL:    strings.TrimRight(getenv("GEMINI_BASE_URL", "https://generativelanguage.googleapis.com/v1beta/openai"), "/"),
		ollamaURL:    strings.TrimRight(getenv("OLLAMA_URL", "http://localhost:11434"), "/"),
	}
	if c.adminPort, err = port("ADMIN_PORT", 9090); err != nil {
		return err
	}
	if c.sitePort, err = port("SITE_PORT", 8080); err != nil {
		return err
	}
	if c.sitePort == c.adminPort {
		return errors.New("SITE_PORT and ADMIN_PORT must differ")
	}
	if os.Getenv("SITE_PUBLIC_PORT") != "" {
		if c.sitePublicPort, err = port("SITE_PUBLIC_PORT", 0); err != nil {
			return err
		}
	}
	if c.maxUpload, err = megabytes("MAX_UPLOAD_MB", 200); err != nil {
		return err
	}
	if c.maxExtract, err = megabytes("MAX_EXTRACT_MB", 1024); err != nil {
		return err
	}
	if c.siteDir, err = filepath.Abs(getenv("SITE_DIR", "site")); err != nil {
		return err
	}
	if dir := os.Getenv("AI_DIR"); dir != "" {
		if c.aiDir, err = filepath.Abs(dir); err != nil {
			return err
		}
		if inside(c.siteDir, c.aiDir) {
			return errors.New("AI_DIR must not be in SITE_DIR, where everything is public")
		}
	}
	cfg = c
	return nil
}

package main

import (
	"bytes"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// The preview shows the site with the draft applied, at /preview/<key>/ on the admin port.
//
// An AI wrote parts of these pages, so they must not act as the logged-in user. The sandbox header gives them
// an origin of their own: their scripts run, but cannot read the admin page or its API. The browser then sends
// no login cookie either, so the address holds a key instead. It allows only reading, and ends with the login.

const (
	previewPrefix  = "/preview/"
	maxPreviewEdit = 10 << 20 // bytes; larger text files are sent without fixing their links
)

// previewURL returns the address of the preview for this login.
func previewURL(id string) (string, error) {
	authMu.Lock()
	defer authMu.Unlock()
	s, ok := sessions[id]
	if !ok {
		return "", herr(401, "unauthorized")
	}
	if s.preview == "" {
		b := make([]byte, 32)
		rand.Read(b)
		s.preview = hex.EncodeToString(b)
		sessions[id] = s
	}
	return previewPrefix + s.preview + "/", nil
}

func previewAllowed(key string) bool {
	authMu.Lock()
	defer authMu.Unlock()
	for _, s := range sessions {
		if s.preview != "" && subtle.ConstantTimeCompare([]byte(s.preview), []byte(key)) == 1 {
			return s.expires.After(time.Now()) && findUser(users, s.user) != nil
		}
	}
	return false
}

// hidePreviewKey removes the key from a path that will be logged.
func hidePreviewKey(p string) string {
	rest, ok := strings.CutPrefix(p, previewPrefix)
	if !ok {
		return p
	}
	_, rest, _ = strings.Cut(rest, "/")
	return previewPrefix + "***/" + rest
}

// openPreview opens what a visitor would get for name (without a leading slash) after accepting the draft.
// Like the site, it answers a folder with its index.html.
func openPreview(name string) (f *os.File, file string, err error) {
	draftMu.Lock()
	defer draftMu.Unlock()
	changes, _, err := loadDraft()
	if err != nil {
		return nil, "", err
	}
	root, err := realRoot()
	if err != nil {
		return nil, "", err
	}
	for _, file := range []string{name, path.Join(name, "index.html")} {
		if c, ok := changes[file]; ok {
			if c.Blob == "" {
				continue
			}
			f, err := os.Open(blobFile(c.Blob))
			return f, file, err
		}
		real, err := filepath.EvalSymlinks(filepath.Join(root, filepath.FromSlash(file)))
		if err != nil || !inside(root, real) || hasTmpSegment(file) {
			continue
		}
		if st, err := os.Stat(real); err != nil || !st.Mode().IsRegular() {
			continue
		}
		f, err := os.Open(real)
		return f, file, err
	}
	return nil, "", fs.ErrNotExist
}

// Links such as /style.css would leave /preview/<key>/, so they get it in front. Links that a script puts
// together are not found.
var (
	rootLink   = regexp.MustCompile(`(?i)(\s(?:(?:xlink:)?href|(?:data-)?src|(?:form)?action|poster|data)\s*=\s*["']?|url\(\s*["']?|@import\s*["']|\bfrom\s*["']|\bimport\s*\(?\s*["'])/([^/]|$)`)
	rootSrcset = regexp.MustCompile(`(?i)\s(?:data-|image)?srcset\s*=\s*(?:"[^"]*"|'[^']*')`)
	rootInSet  = regexp.MustCompile(`(["',]\s*)/([^/])`)
)

func fixLinks(b []byte, base string) []byte {
	with := []byte("${1}" + base + "${2}")
	b = rootLink.ReplaceAll(b, with)
	return rootSrcset.ReplaceAllFunc(b, func(set []byte) []byte { return rootInSet.ReplaceAll(set, with) })
}

func previewHandler(w http.ResponseWriter, r *http.Request) error {
	key, name, slash := strings.Cut(strings.TrimPrefix(r.URL.Path, previewPrefix), "/")
	h := w.Header()
	h.Set("Content-Security-Policy", "sandbox allow-scripts allow-forms allow-popups")
	h.Set("Cache-Control", "private, no-store")
	h.Del("X-Frame-Options") // the admin page shows it in a frame, and a page may have frames of its own
	if !slash || !previewAllowed(key) || cfg.aiDir == "" {
		plain(w, http.StatusNotFound, "This preview has ended. Open it again in the AI tab.")
		return nil
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.Set("Allow", "GET, HEAD")
		plain(w, http.StatusMethodNotAllowed, "The preview only shows pages.")
		return nil
	}
	if strings.ContainsRune(name, 0) {
		return herr(400, "bad path")
	}
	// Scripts of type module and fonts are read with CORS, which an origin of its own would fail.
	h.Set("Access-Control-Allow-Origin", "*")

	status := http.StatusOK
	f, file, err := openPreview(strings.TrimPrefix(path.Clean("/"+name), "/"))
	if errors.Is(err, fs.ErrNotExist) {
		status = http.StatusNotFound
		f, file, err = openPreview("404.html")
	}
	if errors.Is(err, fs.ErrNotExist) {
		plain(w, status, "Not found")
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	ext := strings.ToLower(filepath.Ext(file))
	ct, ok := contentTypes[ext]
	if !ok {
		ct = "application/octet-stream"
	}
	h.Set("Content-Type", ct)

	var content io.ReadSeeker = f
	switch ext {
	case ".html", ".css", ".js", ".mjs":
		if st.Size() <= maxPreviewEdit {
			b, err := io.ReadAll(f)
			if err != nil {
				return err
			}
			content = bytes.NewReader(fixLinks(b, previewPrefix+key+"/"))
		}
	}
	if status != http.StatusOK {
		w.WriteHeader(status)
		if r.Method == http.MethodGet {
			io.Copy(w, content)
		}
		return nil
	}
	http.ServeContent(w, r, "", time.Time{}, content)
	return nil
}

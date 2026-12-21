package main

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

var contentTypes = map[string]string{
	".html":  "text/html; charset=utf-8",
	".css":   "text/css; charset=utf-8",
	".js":    "text/javascript; charset=utf-8",
	".mjs":   "text/javascript; charset=utf-8",
	".json":  "application/json; charset=utf-8",
	".xml":   "application/xml; charset=utf-8",
	".txt":   "text/plain; charset=utf-8",
	".svg":   "image/svg+xml",
	".png":   "image/png",
	".jpg":   "image/jpeg",
	".jpeg":  "image/jpeg",
	".webp":  "image/webp",
	".gif":   "image/gif",
	".ico":   "image/x-icon",
	".woff":  "font/woff",
	".woff2": "font/woff2",
	".pdf":   "application/pdf",
}

// fileAt returns p if it is a file, or its index.html if it is a directory, else "".
func fileAt(p string) string {
	s, err := os.Stat(p)
	switch {
	case err != nil:
		return ""
	case s.Mode().IsRegular():
		return p
	case s.IsDir():
		return fileAt(filepath.Join(p, "index.html"))
	}
	return ""
}

func hasTmpSegment(pathname string) bool {
	for _, seg := range strings.Split(pathname, "/") {
		if strings.HasPrefix(seg, tmpPrefix) {
			return true
		}
	}
	return false
}

func plain(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "text/plain")
	w.WriteHeader(status)
	io.WriteString(w, body)
}

func siteHandler(w http.ResponseWriter, r *http.Request) {
	if wait := throttle(remoteIP(r)); wait > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(wait))
		plain(w, http.StatusTooManyRequests, "Too many requests")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	root, err := realRoot()
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	pathname := r.URL.Path
	if strings.ContainsRune(pathname, 0) {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	target := filepath.Join(root, filepath.FromSlash("."+pathname))
	if !inside(root, target) {
		w.WriteHeader(http.StatusForbidden)
		return
	}

	file, status := "", http.StatusOK
	if !hasTmpSegment(pathname) {
		file = fileAt(target)
	}
	if file == "" {
		status = http.StatusNotFound
		if file = fileAt(filepath.Join(root, "404.html")); file == "" {
			plain(w, status, "Not found")
			return
		}
	}
	real, err := filepath.EvalSymlinks(file)
	if err != nil || !inside(root, real) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	f, err := os.Open(real)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}

	ext := strings.ToLower(filepath.Ext(file))
	if r.Method == http.MethodGet && status == http.StatusOK && ext == ".html" {
		countView()
	}
	// Whole seconds, as in the Last-Modified header. A 304 needs an exact match: files unpacked from an
	// archive keep their old mtimes, so "client copy is newer" must not count as "unchanged".
	lastModified := st.ModTime().UTC().Truncate(time.Second)
	if status == http.StatusOK {
		if since, err := http.ParseTime(r.Header.Get("If-Modified-Since")); err == nil && since.Equal(lastModified) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	h := w.Header()
	if ct, ok := contentTypes[ext]; ok {
		h.Set("Content-Type", ct)
	} else {
		h.Set("Content-Type", "application/octet-stream")
	}
	if strings.HasPrefix(pathname, "/_astro/") && status == http.StatusOK {
		h.Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		h.Set("Cache-Control", "no-cache")
	}
	h.Set("Last-Modified", lastModified.Format(http.TimeFormat))
	h.Set("X-Content-Type-Options", "nosniff")
	if status == http.StatusOK {
		// ServeContent adds Content-Length, HEAD handling and byte ranges. Its own date checks stay off
		// because the modtime is zero; the exact-match check above replaces them.
		http.ServeContent(w, r, "", time.Time{}, f)
		return
	}
	h.Set("Content-Length", strconv.FormatInt(st.Size(), 10))
	w.WriteHeader(status)
	if r.Method == http.MethodGet {
		io.Copy(w, f)
	}
}

func siteServer() *http.Server {
	return &http.Server{
		Addr:              hostPort(cfg.siteHost, cfg.sitePort),
		Handler:           serve("site", http.HandlerFunc(siteHandler), countStatus),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
}

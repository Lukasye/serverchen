package server

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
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

func contentType(ext string) string {
	if ct, ok := contentTypes[ext]; ok {
		return ct
	}
	return "application/octet-stream"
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

// A visitor who takes less than sendChunk bytes in stallTimeout is cut off. Otherwise clients that stop
// reading could hold connections and open files forever. A variable only so that tests can lower it.
var stallTimeout = time.Minute

const sendChunk = 256 << 10

// steadyWriter gives every chunk of a file its own write deadline, so a large download may take as long
// as it needs while it makes progress.
type steadyWriter struct{ http.ResponseWriter }

func (w steadyWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w steadyWriter) ReadFrom(r io.Reader) (total int64, err error) {
	// sendfile(2) works through one LimitedReader but not two, so take the caller's apart.
	left := int64(math.MaxInt64)
	if l, ok := r.(*io.LimitedReader); ok {
		r, left = l.R, l.N
		defer func() { l.N -= total }()
	}
	rc := http.NewResponseController(w.ResponseWriter)
	for left > 0 {
		if err := rc.SetWriteDeadline(time.Now().Add(stallTimeout)); err != nil {
			return total, err
		}
		want := min(left, sendChunk)
		n, err := io.Copy(w.ResponseWriter, &io.LimitedReader{R: r, N: want})
		total += n
		left -= n
		if err != nil || n < want {
			return total, err
		}
	}
	return total, nil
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
	pathname := r.URL.Path
	if strings.ContainsRune(pathname, 0) {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	rel := filepath.Clean(filepath.FromSlash("." + pathname))
	if !filepath.IsLocal(rel) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	root, err := os.OpenRoot(cfg.siteDir)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	defer root.Close()

	status := http.StatusOK
	f, st, name, err := openPage(root, rel)
	if errors.Is(err, fs.ErrNotExist) {
		status = http.StatusNotFound
		f, st, name, err = openPage(root, "404.html")
	}
	switch {
	case errors.Is(err, fs.ErrNotExist):
		plain(w, status, "Not found")
		return
	case errors.Is(err, errOutside):
		w.WriteHeader(http.StatusForbidden)
		return
	case err != nil:
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	defer f.Close()

	ext := strings.ToLower(filepath.Ext(name))
	if r.Method == http.MethodGet && status == http.StatusOK && ext == ".html" {
		countView()
	}
	h := w.Header()
	h.Set("Content-Type", contentType(ext))
	h.Set("X-Content-Type-Options", "nosniff")
	if strings.HasPrefix(pathname, "/_astro/") && status == http.StatusOK {
		h.Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		h.Set("Cache-Control", "no-cache")
	}
	w = steadyWriter{w}
	if status != http.StatusOK {
		h.Set("Content-Length", strconv.FormatInt(st.Size(), 10))
		w.WriteHeader(status)
		if r.Method == http.MethodGet {
			io.Copy(w, f)
		}
		return
	}
	sendFile(w, r, f, st, name)
}

// openPage opens what the site shows for a path: the file, or a folder's index.html.
func openPage(root *os.Root, rel string) (f *os.File, st fs.FileInfo, name string, err error) {
	if hasTmpSegment(filepath.ToSlash(rel)) {
		return nil, nil, "", fs.ErrNotExist
	}
	for {
		f, st, err = openInSite(root, rel)
		if err != errIsDir {
			return f, st, rel, err
		}
		rel = filepath.Join(rel, "index.html")
	}
}

// sendFile sends a file, compressed if that helps, or a 304 if the browser already has it.
func sendFile(w http.ResponseWriter, r *http.Request, f *os.File, st fs.FileInfo, name string) {
	// Last-Modified has whole seconds, so two different files saved within one second look alike, and a
	// file unpacked from an archive can carry any date. The ETag (exact mtime + size) tells them apart;
	// browsers send it back. A date-only client gets a 304 only on an exact date match for a file that
	// has not changed for 2 s, so a stale copy can never look "unchanged".
	h := w.Header()
	version := fmt.Sprintf("%x-%x", st.ModTime().UnixNano(), st.Size())
	lastModified := st.ModTime().UTC().Truncate(time.Second)
	h.Set("Last-Modified", lastModified.Format(http.TimeFormat))

	var content io.ReadSeeker = f
	if gzipTypes[strings.ToLower(filepath.Ext(name))] && st.Size() >= minGzipFile && st.Size() <= maxGzipFile {
		h.Set("Vary", "Accept-Encoding")
		// A range counts in bytes of the plain file.
		if acceptsGzip(r) && r.Header.Get("Range") == "" {
			// If compressing fails, sending the file itself will tell whether it can be read.
			if b, err := siteGzip.get(name, version, f, st.Size()); err == nil && b != nil {
				content = bytes.NewReader(b)
				version += "-gzip"
				h.Set("Content-Encoding", "gzip")
				h.Set("Content-Length", strconv.Itoa(len(b))) // ServeContent leaves it out with an encoding
			}
		}
	}
	h.Set("Etag", `"`+version+`"`)
	if r.Header.Get("If-None-Match") == "" && time.Since(st.ModTime()) >= 2*time.Second {
		if since, err := http.ParseTime(r.Header.Get("If-Modified-Since")); err == nil && since.Equal(lastModified) {
			h.Del("Content-Encoding")
			h.Del("Content-Length")
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	// ServeContent adds Content-Length, HEAD handling, byte ranges and the If-None-Match check against
	// the ETag above. Its own date checks stay off because the modtime is zero.
	http.ServeContent(w, r, "", time.Time{}, content)
}

func siteServer() *http.Server {
	return &http.Server{
		Addr:              hostPort(cfg.siteHost, cfg.sitePort),
		Handler:           serve("site", http.HandlerFunc(siteHandler), countStatus),
		ReadHeaderTimeout: 10 * time.Second,
		WriteTimeout:      stallTimeout, // steadyWriter extends it while a file is being sent
		IdleTimeout:       60 * time.Second,
	}
}

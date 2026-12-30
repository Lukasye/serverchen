package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// httpError is an error that carries the HTTP status to answer with.
type httpError struct {
	status int
	msg    string
}

func (e *httpError) Error() string { return e.msg }

func herr(status int, msg string) error { return &httpError{status, msg} }

// statusWriter remembers the status code so it can be counted and logged.
type statusWriter struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (w *statusWriter) WriteHeader(code int) {
	if !w.wrote {
		w.status, w.wrote = code, true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if !w.wrote {
		w.status, w.wrote = http.StatusOK, true
	}
	return w.ResponseWriter.Write(b)
}

// ReadFrom keeps sendfile(2) available for file responses.
func (w *statusWriter) ReadFrom(r io.Reader) (int64, error) {
	if !w.wrote {
		w.status, w.wrote = http.StatusOK, true
	}
	if rf, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		return rf.ReadFrom(r)
	}
	return io.Copy(struct{ io.Writer }{w.ResponseWriter}, r)
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func remoteIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// serve wraps a handler with status capture, optional access logging and a hook run with the final status.
// The log has the IP, which stats deliberately do not, hence opt-in (LOG_REQUESTS).
func serve(name string, h http.Handler, after func(status int)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		defer func() {
			if after != nil {
				after(sw.status)
			}
			if cfg.logRequests {
				// Cookies and query strings can carry secrets; log the path only.
				fmt.Printf("%s %s %s %s %s %d %dms %s\n", time.Now().UTC().Format("2006-01-02T15:04:05.000Z"), name,
					remoteIP(r), r.Method, hidePreviewKey(strings.SplitN(r.RequestURI, "?", 2)[0]), sw.status,
					time.Since(start).Milliseconds(), strconv.Quote(orDash(r.UserAgent())))
			}
		}()
		h.ServeHTTP(sw, r)
	})
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func sendJSON(w http.ResponseWriter, status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		status, b = http.StatusInternalServerError, []byte(`{"error":"internal error"}`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write(b)
}

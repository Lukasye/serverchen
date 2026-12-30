package server

import (
	"bytes"
	"embed"
	"net/http"
	"path"
	"time"
)

// The admin page: plain HTML, CSS and JS, no build step, no external assets.
//
//go:embed ui
var uiFiles embed.FS

// uiPolicy lets the admin page load only its own files, so that text from a site, a user or an AI can never run
// as a script. Frames are the exception: the site for the Preview tab can be anywhere.
const uiPolicy = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; " +
	"frame-src http: https:; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"

func uiFile(name string) func(http.ResponseWriter, *http.Request, *identity) error {
	b, err := uiFiles.ReadFile("ui/" + name)
	if err != nil {
		panic(err) // a wrong name in the list of routes
	}
	tag := `"` + sha(b)[:16] + `"`
	return func(w http.ResponseWriter, r *http.Request, _ *identity) error {
		h := w.Header()
		h.Set("Content-Type", contentType(path.Ext(name)))
		h.Set("Cache-Control", "no-cache") // ask each time: an update of the server must show at once
		h.Set("Content-Security-Policy", uiPolicy)
		h.Set("Etag", tag)
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(b))
		return nil
	}
}

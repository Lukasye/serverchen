package main

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

func readJSON(r *http.Request) (map[string]any, error) { return readJSONUpTo(r, 4096) }

func readJSONUpTo(r *http.Request, limit int) (map[string]any, error) {
	b, err := io.ReadAll(io.LimitReader(r.Body, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(b) > limit {
		return nil, herr(413, "body too large")
	}
	out := map[string]any{}
	if len(b) > 0 {
		if err := json.Unmarshal(b, &out); err != nil {
			return nil, herr(400, "invalid JSON")
		}
	}
	return out, nil
}

func pathParam(r *http.Request, required bool) (string, error) {
	rel := r.URL.Query().Get("path")
	if required && rel == "" {
		return "", herr(400, "path required")
	}
	return rel, nil
}

// attachment names the download; RFC 5987 percent-encoding.
func attachment(name string) string {
	esc := url.QueryEscape(name)
	out := make([]byte, 0, len(esc))
	for i := 0; i < len(esc); i++ {
		if esc[i] == '+' {
			out = append(out, "%20"...)
		} else {
			out = append(out, esc[i])
		}
	}
	return "attachment; filename*=UTF-8''" + string(out)
}

func adminRoute(w http.ResponseWriter, r *http.Request) error {
	key := r.Method + " " + r.URL.Path
	q := r.URL.Query()

	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")

	if strings.HasPrefix(r.URL.Path, previewPrefix) {
		return previewHandler(w, r)
	}

	// Cookies are shared across ports of one host, so the site on :8080 could otherwise
	// make the browser send authenticated requests to the admin port. Same-origin only.
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		if origin := r.Header.Get("Origin"); origin != "" {
			u, err := url.Parse(origin)
			if err != nil || u.Host != r.Host {
				return herr(403, "cross-origin request refused")
			}
		}
	}

	switch key {
	case "GET /":
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Cache-Control", "no-store")
		w.Write(uiHTML)
		return nil
	case "POST /api/login":
		in, err := readJSON(r)
		if err != nil {
			return err
		}
		name, _ := in["username"].(string)
		pw, _ := in["password"].(string)
		code, _ := in["code"].(string)
		cookie, err := login(r, name, pw, code)
		if err == errNeedCode {
			sendJSON(w, 401, map[string]any{"error": err.Error(), "needCode": true})
			return nil
		}
		if err != nil {
			return err
		}
		h.Set("Set-Cookie", cookie)
		sendJSON(w, 200, map[string]bool{"ok": true})
		return nil
	case "POST /api/logout":
		h.Set("Set-Cookie", logout(r))
		sendJSON(w, 200, map[string]bool{"ok": true})
		return nil
	}
	who := authenticate(r)
	if who == nil {
		return herr(401, "unauthorized")
	}
	if who.mustChange && key != "GET /api/me" && key != "POST /api/password" {
		return herr(403, "choose your own password first")
	}
	if who.mustSetUpTOTP && !who.mustChange && key != "GET /api/me" && key != "POST /api/totp/setup" && key != "POST /api/totp" {
		return herr(403, "two-factor login is now required, reload the page to set it up")
	}
	if handled, err := accountRoute(w, r, who); handled {
		return err
	}
	if handled, err := draftRoute(w, r, who); handled {
		return err
	}

	ok := func() error { sendJSON(w, 200, map[string]bool{"ok": true}); return nil }
	switch key {
	case "GET /api/info":
		p := cfg.sitePort
		if cfg.sitePublicPort != 0 {
			p = cfg.sitePublicPort
		}
		sendJSON(w, 200, map[string]any{"sitePort": p, "siteDir": cfg.siteDir, "publicUrl": cfg.publicURL})
		return nil

	case "GET /api/files":
		rel, _ := pathParam(r, false)
		entries, err := list(rel)
		if err != nil {
			return err
		}
		sendJSON(w, 200, map[string]any{"path": rel, "entries": entries})
		return nil

	case "GET /api/file":
		rel, _ := pathParam(r, false)
		f, st, err := openDownload(rel)
		if err != nil {
			return err
		}
		defer f.Close()
		h.Set("Content-Type", "application/octet-stream")
		h.Set("Content-Length", strconv.FormatInt(st.Size(), 10))
		h.Set("Content-Disposition", attachment(st.Name()))
		io.Copy(w, f)
		return nil

	case "GET /api/zip":
		rel, _ := pathParam(r, false)
		items, total, name, err := zipPlan(rel)
		if err != nil {
			return err
		}
		prog := &zipProg{}
		prog.total.Store(total)
		defer trackZip(q.Get("id"), prog)()
		h.Set("Content-Type", "application/zip")
		h.Set("Content-Disposition", attachment(name))
		w.WriteHeader(200)
		if err := writeZip(w, items, prog, r); err != nil {
			panic(http.ErrAbortHandler) // truncated stream: drop the connection so the client sees a failure
		}
		return nil

	case "GET /api/zip-progress":
		done, total := zipProgressOf(q.Get("id"))
		sendJSON(w, 200, map[string]int64{"done": done, "total": total})
		return nil

	case "GET /api/stats":
		sendJSON(w, 200, map[string]any{"hours": history()})
		return nil

	case "GET /api/settings":
		sendJSON(w, 200, struct {
			Settings
			VersionsAvailable bool `json:"versionsAvailable"`
			MaxPerMinute      int  `json:"maxPerMinute"`
			MaxKeep           int  `json:"maxKeep"`
		}{getSettings(), cfg.versionsDir != "", maxPerMinute, maxKeep})
		return nil

	case "PUT /api/settings":
		in, err := readJSON(r)
		if err != nil {
			return err
		}
		next, err := parseSettings(in)
		if err != nil {
			return err
		}
		if err := updateSettings(next); err != nil {
			return err
		}
		pruneVersions()
		sendJSON(w, 200, getSettings())
		return nil

	case "GET /api/versions":
		sendJSON(w, 200, map[string]any{"versions": listVersions()})
		return nil

	case "POST /api/versions/restore":
		if err := restoreVersion(q.Get("id"), who.name); err != nil {
			return err
		}
		return ok()

	case "PUT /api/file":
		rel, err := pathParam(r, true)
		if err != nil {
			return err
		}
		if err := writeFile(rel, r.Body); err != nil {
			return err
		}
		return ok()

	case "DELETE /api/file":
		rel, err := pathParam(r, true)
		if err != nil {
			return err
		}
		if err := remove(rel); err != nil {
			return err
		}
		return ok()

	case "POST /api/mkdir":
		rel, err := pathParam(r, true)
		if err != nil {
			return err
		}
		if err := makeDir(rel); err != nil {
			return err
		}
		return ok()

	case "POST /api/extract":
		rel, _ := pathParam(r, false)
		strip := 0
		if q.Get("strip") == "1" {
			strip = 1
		}
		declared, _ := strconv.ParseInt(q.Get("size"), 10, 64)
		if err := extractArchive(rel, r.Body, strip, q.Get("name"), declared, who.name); err != nil {
			return err
		}
		return ok()
	}
	return herr(404, "not found")
}

func adminHandler(w http.ResponseWriter, r *http.Request) {
	err := adminRoute(w, r)
	if err == nil {
		return
	}
	sw, _ := w.(*statusWriter)
	if sw != nil && sw.wrote {
		panic(http.ErrAbortHandler)
	}
	var he *httpError
	if errors.As(err, &he) {
		sendJSON(w, he.status, map[string]string{"error": he.msg})
		return
	}
	log.Print(err)
	sendJSON(w, 500, map[string]string{"error": "internal error"})
}

func adminServer() *http.Server {
	return &http.Server{
		Addr:              hostPort(cfg.adminHost, cfg.adminPort),
		Handler:           serve("admin", http.HandlerFunc(adminHandler), nil),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       10 * time.Minute, // large uploads on a slow link
		IdleTimeout:       60 * time.Second,
	}
}

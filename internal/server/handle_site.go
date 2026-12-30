package server

import (
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// needPath returns the parameter path of requests that must not mean the whole site by accident.
func needPath(r *http.Request) (string, error) {
	rel := r.URL.Query().Get("path")
	if rel == "" {
		return "", herr(400, "path required")
	}
	return rel, nil
}

// attachment names the download; RFC 5987 percent-encoding.
func attachment(name string) string {
	return "attachment; filename*=UTF-8''" + strings.ReplaceAll(url.QueryEscape(name), "+", "%20")
}

func handleInfo(w http.ResponseWriter, _ *http.Request, _ *identity) error {
	p := cfg.sitePort
	if cfg.sitePublicPort != 0 {
		p = cfg.sitePublicPort
	}
	sendJSON(w, 200, map[string]any{"sitePort": p, "siteDir": cfg.siteDir, "publicUrl": cfg.publicURL})
	return nil
}

func handleStats(w http.ResponseWriter, _ *http.Request, _ *identity) error {
	sendJSON(w, 200, map[string]any{"hours": history()})
	return nil
}

func handleList(w http.ResponseWriter, r *http.Request, _ *identity) error {
	rel := r.URL.Query().Get("path")
	entries, err := list(rel)
	if err != nil {
		return err
	}
	sendJSON(w, 200, map[string]any{"path": rel, "entries": entries})
	return nil
}

func handleDownload(w http.ResponseWriter, r *http.Request, _ *identity) error {
	f, st, err := openDownload(r.URL.Query().Get("path"))
	if err != nil {
		return err
	}
	defer f.Close()
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Length", strconv.FormatInt(st.Size(), 10))
	h.Set("Content-Disposition", attachment(st.Name()))
	io.Copy(w, f)
	return nil
}

func handleUpload(w http.ResponseWriter, r *http.Request, _ *identity) error {
	rel, err := needPath(r)
	if err != nil {
		return err
	}
	return sendOK(w, writeFile(rel, r.Body))
}

func handleDelete(w http.ResponseWriter, r *http.Request, _ *identity) error {
	rel, err := needPath(r)
	if err != nil {
		return err
	}
	return sendOK(w, remove(rel))
}

func handleMakeDir(w http.ResponseWriter, r *http.Request, _ *identity) error {
	rel, err := needPath(r)
	if err != nil {
		return err
	}
	return sendOK(w, makeDir(rel))
}

func handleExtract(w http.ResponseWriter, r *http.Request, who *identity) error {
	q := r.URL.Query()
	strip := 0
	if q.Get("strip") == "1" {
		strip = 1
	}
	declared, _ := strconv.ParseInt(q.Get("size"), 10, 64)
	return sendOK(w, extractArchive(q.Get("path"), r.Body, strip, q.Get("name"), declared, who.name))
}

func handleZip(w http.ResponseWriter, r *http.Request, _ *identity) error {
	q := r.URL.Query()
	items, total, name, err := zipPlan(q.Get("path"))
	if err != nil {
		return err
	}
	prog := &zipProg{}
	prog.total.Store(total)
	defer trackZip(q.Get("id"), prog)()
	h := w.Header()
	h.Set("Content-Type", "application/zip")
	h.Set("Content-Disposition", attachment(name))
	w.WriteHeader(200)
	if err := writeZip(w, items, prog, r); err != nil {
		panic(http.ErrAbortHandler) // truncated stream: drop the connection so the client sees a failure
	}
	return nil
}

func handleZipProgress(w http.ResponseWriter, r *http.Request, _ *identity) error {
	done, total := zipProgressOf(r.URL.Query().Get("id"))
	sendJSON(w, 200, map[string]int64{"done": done, "total": total})
	return nil
}

func handleSettings(w http.ResponseWriter, _ *http.Request, _ *identity) error {
	sendJSON(w, 200, struct {
		Settings
		VersionsAvailable bool `json:"versionsAvailable"`
		MaxPerMinute      int  `json:"maxPerMinute"`
		MaxKeep           int  `json:"maxKeep"`
	}{getSettings(), cfg.versionsDir != "", maxPerMinute, maxKeep})
	return nil
}

func handleChangeSettings(w http.ResponseWriter, r *http.Request, _ *identity) error {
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
}

func handleVersions(w http.ResponseWriter, _ *http.Request, _ *identity) error {
	sendJSON(w, 200, map[string]any{"versions": listVersions()})
	return nil
}

func handleRestore(w http.ResponseWriter, r *http.Request, who *identity) error {
	return sendOK(w, restoreVersion(r.URL.Query().Get("id"), who.name))
}

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

// The draft is the folder the AI works in. It never touches the site: it holds only the files that differ
// from it, and everything else reads through to the site. A user reviews the draft and accepts it, which
// publishes all of it as one version, or resets it.
//
// AI_DIR/changes.json lists the changes, AI_DIR/blobs/<sha256> holds the new contents.

// change is one file that accepting the draft creates, replaces or deletes.
type change struct {
	Base string `json:"base"` // state of the site's file when the draft first changed it, see siteState
	Blob string `json:"blob"` // sha256 of the new content; empty: the file is deleted
	User string `json:"user"` // who changed it last
	Time int64  `json:"time"` // ms since the epoch
}

const (
	maxDraftFile  = 1 << 20 // bytes; the AI edits text, and a person has to review it
	maxDraftFiles = 200
	notAFile      = "other" // siteState of a folder, a symlink or the like
)

// draftMu guards the draft. Take it before siteMu, never after.
var draftMu sync.Mutex

func sha(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func isText(b []byte) bool { return utf8.Valid(b) && bytes.IndexByte(b, 0) < 0 }

func blobFile(hash string) string { return filepath.Join(cfg.aiDir, "blobs", hash) }

// draftPath cleans a user-supplied path, so that each file has one name in the draft, and returns its
// place in the site.
func draftPath(rel string) (clean, abs string, err error) {
	abs, err = resolveSafe(rel)
	if errors.Is(err, syscall.ENOTDIR) {
		return "", "", herr(409, "a parent folder of "+rel+" is a file")
	}
	if err != nil {
		return "", "", err
	}
	root, err := realRoot()
	if err != nil {
		return "", "", err
	}
	if abs == root {
		return "", "", herr(400, "path required")
	}
	clean, err = filepath.Rel(root, abs)
	if err != nil {
		return "", "", err
	}
	clean = filepath.ToSlash(clean)
	for _, part := range strings.Split(clean, "/") {
		if strings.HasPrefix(part, tmpPrefix) {
			return "", "", herr(400, "reserved file name")
		}
	}
	return clean, abs, nil
}

// siteState identifies the content of a site file: its sha256, "" if there is none, or notAFile.
func siteState(abs string) (string, error) {
	l, err := os.Lstat(abs)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if errors.Is(err, syscall.ENOTDIR) || (err == nil && !l.Mode().IsRegular()) {
		return notAFile, nil
	}
	if err != nil {
		return "", err
	}
	f, err := os.Open(abs)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// loadDraft returns the changes and their revision, which is different after every change.
func loadDraft() (map[string]change, string, error) {
	changes := map[string]change{}
	b, err := os.ReadFile(filepath.Join(cfg.aiDir, "changes.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return changes, sha(nil), nil
	}
	if err != nil {
		return nil, "", err
	}
	if err := json.Unmarshal(b, &changes); err != nil || changes == nil {
		return nil, "", herr(409, "the AI folder is damaged, reset it")
	}
	return changes, sha(b), nil
}

// saveDraft writes the list of changes and then deletes the contents that it no longer needs.
func saveDraft(changes map[string]change) error {
	b, err := json.Marshal(changes)
	if err != nil {
		return err
	}
	if err := writeFileAtomic(filepath.Join(cfg.aiDir, "changes.json"), b, 0o600); err != nil {
		return err
	}
	used := map[string]bool{}
	for _, c := range changes {
		used[c.Blob] = true
	}
	blobs, _ := os.ReadDir(filepath.Join(cfg.aiDir, "blobs"))
	for _, e := range blobs {
		if !used[e.Name()] {
			os.Remove(blobFile(e.Name()))
		}
	}
	return nil
}

// draftRead returns a text file as it would be after accepting the draft.
func draftRead(rel string) ([]byte, error) {
	rel, abs, err := draftPath(rel)
	if err != nil {
		return nil, err
	}
	draftMu.Lock()
	defer draftMu.Unlock()
	changes, _, err := loadDraft()
	if err != nil {
		return nil, err
	}
	if c, ok := changes[rel]; ok {
		if c.Blob == "" {
			return nil, herr(404, "file not found")
		}
		return os.ReadFile(blobFile(c.Blob))
	}
	return readText(abs)
}

// readText reads a site file that the AI can work with.
func readText(abs string) ([]byte, error) {
	l, err := os.Lstat(abs)
	if err != nil || !l.Mode().IsRegular() {
		return nil, herr(404, "file not found")
	}
	if l.Size() > maxDraftFile {
		return nil, herr(422, "file too large for AI editing")
	}
	b, err := os.ReadFile(abs)
	if err != nil {
		return nil, err
	}
	if !isText(b) {
		return nil, herr(422, "not a text file")
	}
	return b, nil
}

type draftFile struct {
	path string
	size int64
}

// draftList lists all files as they would be after accepting the draft.
func draftList() ([]draftFile, error) {
	draftMu.Lock()
	defer draftMu.Unlock()
	changes, _, err := loadDraft()
	if err != nil {
		return nil, err
	}
	var out []draftFile
	err = exclusive(func() error {
		items, _, _, err := zipPlan("")
		for _, it := range items {
			if _, changed := changes[it.name]; !changed {
				out = append(out, draftFile{it.name, it.info.Size()})
			}
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	for p, c := range changes {
		if c.Blob == "" {
			continue
		}
		info, err := os.Stat(blobFile(c.Blob))
		if err != nil {
			return nil, err
		}
		out = append(out, draftFile{p, info.Size()})
	}
	slices.SortFunc(out, func(a, b draftFile) int { return strings.Compare(a.path, b.path) })
	return out, nil
}

// draftWrite puts a new or changed text file into the draft.
func draftWrite(rel string, content []byte, user string) error {
	if len(content) > maxDraftFile {
		return herr(413, "file too large for AI editing")
	}
	if !isText(content) {
		return herr(422, "not a text file")
	}
	return changeDraft(rel, user, func(rel, abs string, c *change, changes map[string]change) error {
		for p, other := range changes {
			if other.Blob != "" && (strings.HasPrefix(p, rel+"/") || strings.HasPrefix(rel, p+"/")) {
				return herr(409, rel+" conflicts with "+p+": one would have to be a folder")
			}
		}
		if c.Base != "" && c.Blob == "" {
			// First edit of an existing file: a person could not review one that is not text.
			if _, err := readText(abs); err != nil {
				return err
			}
		}
		return c.set(content)
	})
}

// set stores the new content of a changed file.
func (c *change) set(content []byte) error {
	c.Blob = sha(content)
	if err := os.MkdirAll(filepath.Join(cfg.aiDir, "blobs"), 0o700); err != nil {
		return err
	}
	return writeFileAtomic(blobFile(c.Blob), content, 0o600)
}

// draftReplace replaces the only occurrence of a text in a file.
func draftReplace(rel, from, to, user string) error {
	if from == "" {
		return herr(400, "old_text is empty")
	}
	return changeDraft(rel, user, func(rel, abs string, c *change, changes map[string]change) error {
		var b []byte
		var err error
		if _, changed := changes[rel]; !changed {
			b, err = readText(abs)
		} else if c.Blob == "" {
			err = herr(404, "file not found")
		} else {
			b, err = os.ReadFile(blobFile(c.Blob))
		}
		if err != nil {
			return err
		}
		text := string(b)
		if !strings.Contains(text, from) && strings.Contains(text, "\r\n") {
			// A file with Windows line breaks: the AI usually writes plain ones.
			from, to = windowsLines(from), windowsLines(to)
		}
		switch strings.Count(text, from) {
		case 0:
			return herr(409, "old_text is not in the file, read it again")
		case 1:
		default:
			return herr(409, "old_text occurs more than once, include more of the text around it")
		}
		text = strings.Replace(text, from, to, 1)
		if len(text) > maxDraftFile {
			return herr(413, "file too large for AI editing")
		}
		if !isText([]byte(text)) {
			return herr(422, "not a text file")
		}
		return c.set([]byte(text))
	})
}

func windowsLines(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\n", "\r\n")
}

// draftDelete marks a file as deleted in the draft.
func draftDelete(rel, user string) error {
	return changeDraft(rel, user, func(rel, _ string, c *change, changes map[string]change) error {
		if old, ok := changes[rel]; (ok && old.Blob == "") || (!ok && c.Base == "") {
			return herr(404, "file not found")
		}
		c.Blob = ""
		return nil
	})
}

// changeDraft lets fn edit the change of one file, then saves the draft. A file that ends up as it was
// is no change anymore.
func changeDraft(rel, user string, fn func(rel, abs string, c *change, changes map[string]change) error) error {
	rel, abs, err := draftPath(rel)
	if err != nil {
		return err
	}
	draftMu.Lock()
	defer draftMu.Unlock()
	changes, _, err := loadDraft()
	if err != nil {
		return err
	}
	c, ok := changes[rel]
	if !ok {
		if len(changes) >= maxDraftFiles {
			return herr(409, "too many pending changes, accept or reset them first")
		}
		// Under the lock, so that an upload just swapping the site cannot make the file look missing.
		if err := exclusive(func() error { c.Base, err = siteState(abs); return err }); err != nil {
			return err
		}
		if c.Base == notAFile {
			return herr(409, rel+" is not a regular file")
		}
	}
	if err := fn(rel, abs, &c, changes); err != nil {
		return err
	}
	c.User, c.Time = user, time.Now().UnixMilli()
	if c.Blob == c.Base {
		delete(changes, rel)
	} else {
		changes[rel] = c
	}
	return saveDraft(changes)
}

// resetDraft drops all changes. It also repairs a damaged draft.
func resetDraft() error {
	draftMu.Lock()
	defer draftMu.Unlock()
	return clearDraft()
}

func clearDraft() error {
	if err := os.MkdirAll(cfg.aiDir, 0o700); err != nil {
		return err
	}
	return saveDraft(map[string]change{})
}

// discardChange drops the change of one file.
func discardChange(rel string) error {
	draftMu.Lock()
	defer draftMu.Unlock()
	changes, _, err := loadDraft()
	if err != nil {
		return err
	}
	// The path is a key from draftStatus and touches no file here, so it needs no resolving.
	if _, ok := changes[rel]; !ok {
		return herr(404, "no such change")
	}
	delete(changes, rel)
	return saveDraft(changes)
}

// conflicts reports whether the site's file is no longer the one that the draft changed.
func (c change) conflicts(rel string) (bool, error) {
	_, abs, err := draftPath(rel)
	var he *httpError
	if errors.As(err, &he) {
		return true, nil // the path became unusable, for example because a parent is a file now
	}
	if err != nil {
		return false, err
	}
	state, err := siteState(abs)
	return state != c.Base, err
}

// PendingChange describes a change for the review.
type PendingChange struct {
	Path     string `json:"path"`
	Action   string `json:"action"` // create | edit | delete
	User     string `json:"user"`
	Time     int64  `json:"time"`
	Conflict bool   `json:"conflict"` // the site's file changed since; accepting is refused
}

func draftStatus() ([]PendingChange, string, error) {
	draftMu.Lock()
	defer draftMu.Unlock()
	changes, rev, err := loadDraft()
	if err != nil {
		return nil, "", err
	}
	out := []PendingChange{}
	err = exclusive(func() error {
		for _, p := range slices.Sorted(maps.Keys(changes)) {
			c := changes[p]
			bad, err := c.conflicts(p)
			if err != nil {
				return err
			}
			action := "edit"
			if c.Blob == "" {
				action = "delete"
			} else if c.Base == "" {
				action = "create"
			}
			out = append(out, PendingChange{p, action, c.User, c.Time, bad})
		}
		return nil
	})
	return out, rev, err
}

// draftDiff compares a changed file with the site's current one. ok is false if that one is not text.
func draftDiff(rel string) (h []Hunk, ok bool, err error) {
	draftMu.Lock()
	defer draftMu.Unlock()
	changes, _, err := loadDraft()
	if err != nil {
		return nil, false, err
	}
	c, found := changes[rel]
	if !found {
		return nil, false, herr(404, "no such change")
	}
	var from, to []byte
	if c.Blob != "" {
		if to, err = os.ReadFile(blobFile(c.Blob)); err != nil {
			return nil, false, err
		}
	}
	_, abs, err := draftPath(rel)
	if err != nil {
		return nil, false, err
	}
	if _, serr := os.Lstat(abs); serr == nil {
		var he *httpError
		if from, err = readText(abs); errors.As(err, &he) {
			return []Hunk{}, false, nil
		} else if err != nil {
			return nil, false, err
		}
	}
	return diff(string(from), string(to)), true, nil
}

// acceptDraft publishes all changes at once and empties the draft. rev is the revision that the user
// reviewed: changes made after that must not go live unseen.
func acceptDraft(rev, user string) error {
	draftMu.Lock()
	defer draftMu.Unlock()
	changes, current, err := loadDraft()
	if err != nil {
		return err
	}
	if len(changes) == 0 {
		return herr(409, "there are no changes to accept")
	}
	if rev != current {
		return herr(409, "the changes are not the ones you reviewed anymore, reload them")
	}
	if err := exclusive(func() error { return publish(changes, user) }); err != nil {
		return err
	}
	log.Printf("%s accepted AI changes to %d files", user, len(changes))
	if err := clearDraft(); err != nil {
		log.Printf("the AI changes are live, but the AI folder was not emptied: %v", err)
	}
	return nil
}

// publish applies the changes to the site. The caller holds both locks. Everything that is likely to fail,
// such as a full disk, happens before the first change; after that there are only renames, which are undone
// if one fails.
func publish(changes map[string]change, user string) error {
	paths := slices.Sorted(maps.Keys(changes))
	var bad []string
	for _, p := range paths {
		conflict, err := changes[p].conflicts(p)
		if err != nil {
			return err
		}
		if conflict {
			bad = append(bad, p)
		}
	}
	if len(bad) > 0 {
		return herr(409, "changed on the site in the meantime: "+strings.Join(bad, ", ")+". Discard these changes first")
	}

	root, err := realRoot()
	if err != nil {
		return err
	}
	stage := filepath.Join(root, tmpName()) // in the site, because a rename cannot cross file systems
	if err := os.Mkdir(stage, 0o700); err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	type step struct{ abs, fresh, old string }
	var steps []step
	for i, p := range paths {
		_, abs, err := draftPath(p)
		if err != nil {
			return err
		}
		s := step{abs: abs}
		perm := os.FileMode(0o644)
		if changes[p].Base != "" {
			s.old = filepath.Join(stage, itoa(i)+".old")
			info, err := os.Lstat(abs)
			if err != nil {
				return err
			}
			perm = info.Mode().Perm()
		}
		if blob := changes[p].Blob; blob != "" {
			s.fresh = filepath.Join(stage, itoa(i)+".new")
			b, err := os.ReadFile(blobFile(blob))
			if err != nil {
				return err
			}
			if sha(b) != blob {
				return herr(409, "the AI folder is damaged, reset it")
			}
			if err := os.WriteFile(s.fresh, b, 0o600); err != nil {
				return err
			}
			if err := os.Chmod(s.fresh, perm); err != nil {
				return err
			}
		}
		steps = append(steps, s)
	}

	what := paths[0]
	if len(paths) > 1 {
		what = fmt.Sprintf("%d files", len(paths))
	}
	if err := snapshot("ai", replacedBy{File: what, User: user}); err != nil {
		return err
	}

	var undo []func()
	apply := func(s step) error {
		if s.old != "" {
			if err := os.Rename(s.abs, s.old); err != nil {
				return err
			}
			undo = append(undo, func() { os.Rename(s.old, s.abs) })
		}
		if s.fresh != "" {
			if err := os.MkdirAll(filepath.Dir(s.abs), 0o755); err != nil {
				return err
			}
			if err := os.Rename(s.fresh, s.abs); err != nil {
				return err
			}
			undo = append(undo, func() { os.Remove(s.abs) })
		}
		return nil
	}
	for _, s := range steps {
		if err := apply(s); err != nil {
			for _, fn := range slices.Backward(undo) {
				fn()
			}
			return err
		}
	}
	return nil
}

// draftRoute handles /api/ai and everything below it.
func draftRoute(w http.ResponseWriter, r *http.Request, who *identity) (handled bool, err error) {
	if r.URL.Path != "/api/ai" && !strings.HasPrefix(r.URL.Path, "/api/ai/") {
		return false, nil
	}
	key := r.Method + " " + r.URL.Path
	q := r.URL.Query()
	if cfg.aiDir == "" {
		if key == "GET /api/ai" {
			sendJSON(w, 200, map[string]any{"available": false})
			return true, nil
		}
		return true, herr(409, "AI editing is not configured (set AI_DIR)")
	}

	switch key {
	case "GET /api/ai":
		changes, rev, err := draftStatus()
		if err != nil {
			return true, err
		}
		canUndo := cfg.versionsDir != "" && getSettings().KeepVersions > 0
		sendJSON(w, 200, map[string]any{"available": true, "changes": changes, "rev": rev, "canUndo": canUndo})
		return true, nil

	case "GET /api/ai/diff":
		h, ok, err := draftDiff(q.Get("path"))
		if err != nil {
			return true, err
		}
		sendJSON(w, 200, map[string]any{"hunks": h, "text": ok})
		return true, nil

	case "GET /api/ai/file":
		b, err := draftRead(q.Get("path"))
		if err != nil {
			return true, err
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Write(b)
		return true, nil

	case "POST /api/ai/preview":
		if who.session == "" {
			return true, herr(403, "the preview works only after logging in, not with a token")
		}
		u, err := previewURL(who.session)
		if err != nil {
			return true, err
		}
		sendJSON(w, 200, map[string]string{"url": u})
		return true, nil

	case "PUT /api/ai/file":
		b, rerr := io.ReadAll(io.LimitReader(r.Body, maxDraftFile+1))
		if rerr != nil {
			return true, rerr
		}
		err = draftWrite(q.Get("path"), b, who.name)

	case "DELETE /api/ai/file":
		err = draftDelete(q.Get("path"), who.name)

	case "POST /api/ai/reset":
		if aiBusy() {
			return true, errAIBusy
		}
		note := "The user dropped all pending changes, so the files are as on the live site again."
		if p := q.Get("path"); q.Has("path") {
			err, note = discardChange(p), "The user dropped the pending change to "+p+"."
		} else {
			err = resetDraft()
		}
		if err == nil {
			noteForAI(note)
		}

	case "POST /api/ai/accept":
		// Accepting is a person's decision after a review, so a script cannot do it.
		if who.session == "" {
			return true, herr(403, "changes can be accepted only after logging in, not with a token")
		}
		if aiBusy() {
			return true, errAIBusy
		}
		if err = acceptDraft(q.Get("rev"), who.name); err == nil {
			noteForAI("The user accepted the pending changes, they are live now.")
		}

	default:
		return true, chatRoute(w, r, who)
	}
	if err == nil {
		sendJSON(w, 200, map[string]bool{"ok": true})
	}
	return true, err
}

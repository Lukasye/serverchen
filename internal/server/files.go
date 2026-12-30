package server

import (
	"archive/zip"
	"crypto/rand"
	"encoding/hex"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
)

func tmpName() string {
	b := make([]byte, 6)
	rand.Read(b)
	return tmpPrefix + hex.EncodeToString(b)
}

type Entry struct {
	Name  string  `json:"name"`
	Type  string  `json:"type"` // dir | file | other
	Size  int64   `json:"size"`
	Mtime float64 `json:"mtime"`
}

func list(rel string) ([]Entry, error) {
	dir, err := resolveSafe(rel)
	if err != nil {
		return nil, err
	}
	if s, err := os.Stat(dir); err != nil || !s.IsDir() {
		return nil, herr(404, "directory not found")
	}
	names, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	out := []Entry{}
	for _, n := range names {
		if strings.HasPrefix(n.Name(), tmpPrefix) {
			continue
		}
		l, err := os.Lstat(filepath.Join(dir, n.Name()))
		if err != nil {
			continue
		}
		t := "other"
		switch {
		case l.IsDir():
			t = "dir"
		case l.Mode().IsRegular():
			t = "file"
		}
		out = append(out, Entry{n.Name(), t, l.Size(), float64(l.ModTime().UnixNano()) / 1e6})
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if (a.Type == "dir") != (b.Type == "dir") {
			return a.Type == "dir"
		}
		if la, lb := strings.ToLower(a.Name), strings.ToLower(b.Name); la != lb {
			return la < lb
		}
		return a.Name < b.Name
	})
	return out, nil
}

func writeFile(rel string, body io.Reader) error {
	abs, err := resolveSafe(rel)
	if err != nil {
		return err
	}
	if l, err := os.Lstat(abs); err == nil && l.IsDir() {
		return herr(409, "path is a directory")
	}
	dir := filepath.Dir(abs)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp := filepath.Join(dir, tmpName())
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, io.LimitReader(body, cfg.maxUpload+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > cfg.maxUpload {
		err = herr(413, "upload too large")
	}
	if err == nil {
		err = exclusive(func() error { return os.Rename(tmp, abs) })
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

func makeDir(rel string) error {
	abs, err := resolveSafe(rel)
	if err != nil {
		return err
	}
	return os.MkdirAll(abs, 0o755)
}

func remove(rel string) error {
	abs, err := resolveSafe(rel)
	if err != nil {
		return err
	}
	root, err := realRoot()
	if err != nil {
		return err
	}
	if abs == root {
		return herr(400, "refusing to delete site root")
	}
	return exclusive(func() error {
		if _, err := os.Lstat(abs); err != nil {
			return herr(404, "not found")
		}
		return os.RemoveAll(abs)
	})
}

func openDownload(rel string) (*os.File, os.FileInfo, error) {
	abs, err := resolveSafe(rel)
	if err != nil {
		return nil, nil, err
	}
	s, err := os.Stat(abs)
	if err != nil || !s.Mode().IsRegular() {
		return nil, nil, herr(404, "file not found")
	}
	f, err := os.Open(abs)
	if err != nil {
		return nil, nil, err
	}
	return f, s, nil
}

// ---- zip download ----

type zipProg struct{ done, total atomic.Int64 }

// zipProgress holds the source bytes consumed by running zip downloads, keyed by a client-chosen id.
var (
	zipMu       sync.Mutex
	zipProgress = map[string]*zipProg{}
)

type zipItem struct {
	full, name string
	info       fs.FileInfo
}

// Extensions that are already compressed: stored as is, saving CPU on a small machine.
var stored = map[string]bool{".jpg": true, ".jpeg": true, ".png": true, ".gif": true, ".webp": true, ".woff": true, ".woff2": true, ".zip": true, ".gz": true, ".pdf": true, ".mp4": true}

// zipPlan lists the files of a site folder to zip. It skips symlinks and in-progress temp files.
func zipPlan(rel string) (items []zipItem, total int64, name string, err error) {
	abs, err := resolveSafe(rel)
	if err != nil {
		return
	}
	root, err := realRoot()
	if err != nil {
		return
	}
	if s, serr := os.Stat(abs); serr != nil || !s.IsDir() {
		err = herr(404, "directory not found")
		return
	}
	err = filepath.WalkDir(abs, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return nil // vanished or unreadable: skip
		}
		if p != abs && strings.HasPrefix(d.Name(), tmpPrefix) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		l, lerr := d.Info()
		if lerr != nil || !l.Mode().IsRegular() {
			return nil
		}
		r, _ := filepath.Rel(abs, p)
		items = append(items, zipItem{p, filepath.ToSlash(r), l})
		total += l.Size()
		return nil
	})
	name = "site.zip"
	if abs != root {
		name = filepath.Base(abs) + ".zip"
	}
	return
}

func writeZip(w io.Writer, items []zipItem, prog *zipProg, r *http.Request) error {
	zw := zip.NewWriter(w)
	for _, it := range items {
		if r.Context().Err() != nil {
			return r.Context().Err() // client gone: stop reading source files
		}
		h := &zip.FileHeader{Name: it.name, Method: zip.Deflate, Modified: it.info.ModTime()}
		if stored[strings.ToLower(filepath.Ext(it.name))] {
			h.Method = zip.Store
		}
		h.SetMode(it.info.Mode())
		dst, err := zw.CreateHeader(h)
		if err != nil {
			return err
		}
		f, err := os.Open(it.full)
		if err != nil {
			continue
		}
		_, err = io.Copy(dst, &countReader{f, &prog.done})
		f.Close()
		if err != nil {
			return err
		}
	}
	return zw.Close()
}

type countReader struct {
	r io.Reader
	n *atomic.Int64
}

func (c *countReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n.Add(int64(n))
	return n, err
}

func zipProgressOf(id string) (done, total int64) {
	zipMu.Lock()
	defer zipMu.Unlock()
	if p := zipProgress[id]; p != nil {
		return p.done.Load(), p.total.Load()
	}
	return 0, 0
}

func trackZip(id string, p *zipProg) func() {
	if id == "" {
		return func() {}
	}
	zipMu.Lock()
	zipProgress[id] = p
	zipMu.Unlock()
	return func() {
		zipMu.Lock()
		delete(zipProgress, id)
		zipMu.Unlock()
	}
}

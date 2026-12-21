package main

import (
	"archive/tar"
	"compress/gzip"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Version history: a .tar.gz snapshot of the whole site, taken just before an archive upload
// replaces its content. Only the newest keepVersions snapshots are kept.
type Version struct {
	ID   string `json:"id"`
	Time int64  `json:"time"` // ms since the epoch
	Size int64  `json:"size"`
}

var versionID = regexp.MustCompile(`^(\d{13})-(upload|restore)$`) // older builds also wrote -restore files

var siteMu sync.Mutex

// exclusive runs site-wide replacements (the upload swap) one at a time.
func exclusive(fn func() error) error {
	siteMu.Lock()
	defer siteMu.Unlock()
	return fn()
}

func listVersions() []Version {
	out := []Version{}
	if cfg.versionsDir == "" {
		return out
	}
	files, _ := os.ReadDir(cfg.versionsDir)
	for _, f := range files {
		id, ok := strings.CutSuffix(f.Name(), ".tgz")
		m := versionID.FindStringSubmatch(id)
		if !ok || m == nil {
			continue
		}
		info, err := f.Info()
		if err != nil {
			continue
		}
		t, _ := strconv.ParseInt(m[1], 10, 64)
		out = append(out, Version{id, t, info.Size()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Time > out[j].Time })
	return out
}

// pruneVersions deletes the oldest snapshots beyond keepVersions.
func pruneVersions() {
	keep := getSettings().KeepVersions
	if vs := listVersions(); len(vs) > keep {
		for _, v := range vs[keep:] {
			os.Remove(filepath.Join(cfg.versionsDir, v.ID+".tgz"))
		}
	}
}

// snapshot saves the current site as a new version. Does nothing when history is off.
func snapshot() error {
	if cfg.versionsDir == "" || getSettings().KeepVersions < 1 {
		return nil
	}
	root, err := realRoot()
	if err != nil {
		return err
	}
	if isEmpty(root) {
		return nil // nothing worth saving
	}
	if err := os.MkdirAll(cfg.versionsDir, 0o755); err != nil {
		return err
	}
	tmp := filepath.Join(cfg.versionsDir, tmpName())
	defer os.Remove(tmp)
	if err := writeSnapshot(tmp, root); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(cfg.versionsDir, fmt.Sprintf("%d-upload.tgz", time.Now().UnixMilli()))); err != nil {
		return err
	}
	pruneVersions()
	return nil
}

// isEmpty reports whether the site has no content besides in-progress temp files.
func isEmpty(root string) bool {
	entries, _ := os.ReadDir(root)
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), tmpPrefix) {
			return false
		}
	}
	return true
}

func writeSnapshot(file, root string) error {
	out, err := os.Create(file)
	if err != nil {
		return err
	}
	gz := gzip.NewWriter(out)
	tw := tar.NewWriter(gz)
	werr := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == root {
			return nil
		}
		// Skip in-progress temp files and symlinks.
		if strings.HasPrefix(d.Name(), tmpPrefix) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil || !(info.IsDir() || info.Mode().IsRegular()) {
			return nil
		}
		h, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		h.Name = filepath.ToSlash(rel)
		if info.IsDir() {
			h.Name += "/"
		}
		h.Uname, h.Gname = "", ""
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.CopyN(tw, f, h.Size)
		return err
	})
	for _, c := range []io.Closer{tw, gz, out} {
		if err := c.Close(); werr == nil {
			werr = err
		}
	}
	return werr
}

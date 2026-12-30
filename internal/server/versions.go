package server

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"encoding/json"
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

// Version history: a .tar.gz snapshot of the whole site, taken just before an archive upload,
// a restore or accepted AI changes replace its content. Only the newest keepVersions snapshots are kept.
type Version struct {
	ID          string `json:"id"`
	Time        int64  `json:"time"`        // ms since the epoch
	Reason      string `json:"reason"`      // what replaced the site right after: upload | restore | ai
	Size        int64  `json:"size"`        // the stored .tgz
	File        string `json:"file"`        // the uploaded archive that replaced it, the version id for a restore, or what the AI changed
	ArchiveSize int64  `json:"archiveSize"` // size of that uploaded archive in bytes
	SiteBytes   int64  `json:"siteBytes"`   // total size of the saved site's files, uncompressed
	Files       int    `json:"files"`       // number of files in it
	User        string `json:"user"`        // who uploaded or restored; empty for versions from before there were users
}

// replacedBy says what is about to replace the site, for the version's notes.
type replacedBy struct {
	File string
	Size int64
	User string
}

// notes is saved as <id>.json next to the snapshot.
type notes struct {
	File        string `json:"file"`
	ArchiveSize int64  `json:"archiveSize"`
	SiteBytes   int64  `json:"siteBytes"`
	Files       int    `json:"files"`
	User        string `json:"user"`
}

var versionID = regexp.MustCompile(`^(\d{13})-(upload|restore|ai)$`)

var siteMu sync.Mutex

// exclusive runs changes to the site one at a time.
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
		v := Version{ID: id, Time: t, Reason: m[2], Size: info.Size()}
		if b, err := os.ReadFile(filepath.Join(cfg.versionsDir, id+".json")); err == nil {
			var n notes
			if json.Unmarshal(b, &n) == nil {
				v.File, v.ArchiveSize, v.SiteBytes, v.Files, v.User = n.File, n.ArchiveSize, n.SiteBytes, n.Files, n.User
			}
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Time > out[j].Time })
	return out
}

// pruneVersions deletes the oldest snapshots beyond keepVersions. Those from AI changes count separately:
// a few small edits must not push out the versions from before the last uploads.
func pruneVersions() {
	keep := getSettings().KeepVersions
	seen := map[bool]int{}
	for _, v := range listVersions() {
		ai := v.Reason == "ai"
		if seen[ai]++; seen[ai] > keep {
			os.Remove(filepath.Join(cfg.versionsDir, v.ID+".tgz"))
			os.Remove(filepath.Join(cfg.versionsDir, v.ID+".json"))
		}
	}
}

// versionFile returns the path of a snapshot. The id is validated, so it cannot point anywhere else.
func versionFile(id string) (string, error) {
	if cfg.versionsDir == "" {
		return "", herr(409, "version history is not configured (set VERSIONS_DIR)")
	}
	if !versionID.MatchString(id) {
		return "", herr(400, "bad version id")
	}
	file := filepath.Join(cfg.versionsDir, id+".tgz")
	if s, err := os.Stat(file); err != nil || !s.Mode().IsRegular() {
		return "", herr(404, "version not found")
	}
	return file, nil
}

// snapshot saves the current site as a new version. reason says what is about to replace it.
// Does nothing when history is off.
func snapshot(reason string, by replacedBy) error {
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
	n, err := writeSnapshot(tmp, root)
	if err != nil {
		return err
	}
	n.File, n.ArchiveSize, n.User = by.File, by.Size, by.User
	id := fmt.Sprintf("%d-%s", time.Now().UnixMilli(), reason)
	if b, err := json.Marshal(n); err == nil {
		writeFileAtomic(filepath.Join(cfg.versionsDir, id+".json"), b, 0o644) // notes are optional; the snapshot is not
	}
	if err := os.Rename(tmp, filepath.Join(cfg.versionsDir, id+".tgz")); err != nil {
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

func writeSnapshot(file, root string) (n notes, err error) {
	out, err := os.Create(file)
	if err != nil {
		return n, err
	}
	// Fast gzip and big writes: snapshots run on every upload, on a small CPU and an SD card.
	buf := bufio.NewWriterSize(out, 256<<10)
	gz, _ := gzip.NewWriterLevel(buf, gzip.BestSpeed)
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
		copied, err := io.CopyN(tw, f, h.Size)
		n.Files++
		n.SiteBytes += copied
		return err
	})
	for _, c := range []io.Closer{tw, gz} {
		if err := c.Close(); werr == nil {
			werr = err
		}
	}
	if err := buf.Flush(); werr == nil {
		werr = err
	}
	if err := out.Close(); werr == nil {
		werr = err
	}
	return n, werr
}

// sweepTmp removes leftovers of requests that were cut short by a crash. Nothing is in progress at startup.
func sweepTmp() {
	es, _ := os.ReadDir(cfg.siteDir)
	for _, e := range es {
		if strings.HasPrefix(e.Name(), tmpPrefix) {
			os.RemoveAll(filepath.Join(cfg.siteDir, e.Name()))
		}
	}
}

package server

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// archiveName turns an archive entry name into a clean relative path, dropping `strip` leading
// components. ok is false for entries to skip (the root, the stripped folder itself, macOS metadata).
func archiveName(raw string, strip int, trusted bool) (name string, ok bool, err error) {
	if path.IsAbs(raw) {
		return "", false, herr(422, "unsafe path in archive: "+raw)
	}
	clean := path.Clean(raw)
	if clean == ".." || strings.HasPrefix(clean, "../") {
		return "", false, herr(422, "unsafe path in archive: "+raw)
	}
	if clean == "." {
		return "", false, nil
	}
	parts := strings.Split(clean, "/")
	if strip > 0 {
		if len(parts) <= strip {
			return "", false, nil // the stripped folder itself
		}
		parts = parts[strip:]
	}
	if !trusted && (parts[0] == "__MACOSX" || strings.HasPrefix(parts[len(parts)-1], "._")) {
		return "", false, nil
	}
	return strings.Join(parts, "/"), true, nil
}

// maxItems caps the files and folders one uploaded archive may create: empty ones cost no bytes, but
// they do use up inodes. A variable only so that tests can lower it.
var maxItems = 100_000

// extractor writes entries into a fresh staging dir and enforces the caps on size and number of items.
type extractor struct {
	stage     string
	total     int64
	limit     int64 // cap on the total bytes unpacked, including those of skipped entries
	items     int
	itemLimit int // cap on the files and folders created
}

// capReader fails with a 413 once more than left bytes were read.
type capReader struct {
	r    io.Reader
	left int64
}

func (c *capReader) Read(p []byte) (int, error) {
	if c.left <= 0 {
		return 0, herr(413, "archive expands too large")
	}
	if int64(len(p)) > c.left {
		p = p[:c.left]
	}
	n, err := c.r.Read(p)
	c.left -= int64(n)
	return n, err
}

func (x *extractor) target(name string) (string, error) {
	t := filepath.Join(x.stage, filepath.FromSlash(name))
	if !inside(x.stage, t) {
		return "", herr(422, "unsafe path in archive: "+name)
	}
	return t, nil
}

// count notes one more file or folder.
func (x *extractor) count() error {
	if x.items++; x.items > x.itemLimit {
		return herr(413, "archive has too many files and folders")
	}
	return nil
}

func (x *extractor) dir(name string) error {
	t, err := x.target(name)
	if err != nil {
		return err
	}
	return x.mkdirAll(t, name)
}

// mkdirAll is os.MkdirAll, but counts every folder it creates: one entry can name a long chain of them.
func (x *extractor) mkdirAll(t, name string) error {
	if s, err := os.Stat(t); err == nil && s.IsDir() {
		return nil
	}
	if t != x.stage {
		if err := x.mkdirAll(filepath.Dir(t), name); err != nil {
			return err
		}
	}
	if err := x.count(); err != nil {
		return err
	}
	if err := os.Mkdir(t, 0o755); err != nil {
		return herr(422, "cannot extract "+name)
	}
	return nil
}

// skip reads past an unwanted entry. Its bytes must be unpacked to get to the next one, so they count.
func (x *extractor) skip(r io.Reader) error {
	n, err := io.Copy(io.Discard, io.LimitReader(r, x.limit-x.total+1))
	x.total += n
	if x.total > x.limit {
		return herr(413, "archive expands too large")
	}
	return err
}

// file writes one entry. want is the size the archive declares for it; the bytes actually read must match.
func (x *extractor) file(name string, r io.Reader, mode os.FileMode, want int64) error {
	t, err := x.target(name)
	if err != nil {
		return err
	}
	if err := x.mkdirAll(filepath.Dir(t), name); err != nil {
		return err
	}
	if err := x.count(); err != nil {
		return err
	}
	perm := os.FileMode(0o644)
	if mode&0o111 != 0 {
		perm = 0o755
	}
	f, err := os.OpenFile(t, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	if err != nil {
		return herr(422, "cannot extract "+name)
	}
	n, err := io.Copy(f, io.LimitReader(r, x.limit-x.total+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	x.total += n
	if x.total > x.limit {
		return herr(413, "archive expands too large")
	}
	if err == nil && n != want {
		return herr(422, fmt.Sprintf("size mismatch for %s: archive says %d bytes, got %d", name, want, n))
	}
	return err
}

// extractTar unpacks a .tar.gz into stage. trusted is for our own version snapshots: no caps, nothing skipped.
func extractTar(file, stage string, strip int, trusted bool) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	bad := herr(422, "invalid tar.gz archive")
	gz, err := gzip.NewReader(f)
	if err != nil {
		return bad
	}
	x := &extractor{stage: stage, limit: cfg.maxExtract, itemLimit: maxItems}
	// Headers are unpacked inside tr.Next, where x cannot count them, so the whole stream has a cap too:
	// the contents plus a generous 4 KB of headers per item.
	stream := &capReader{gz, cfg.maxExtract + int64(maxItems)*4096}
	if trusted {
		x.limit, x.itemLimit, stream.left = math.MaxInt64-1, math.MaxInt, math.MaxInt64
	}
	tr := tar.NewReader(stream)
	for {
		var he *httpError
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if errors.As(err, &he) {
			return err
		}
		if err != nil {
			return bad
		}
		name, ok, err := archiveName(h.Name, strip, trusted)
		if err != nil {
			return err
		}
		switch {
		case ok && h.Typeflag == tar.TypeDir:
			err = x.dir(name)
		case ok && h.Typeflag == tar.TypeReg:
			err = x.file(name, tr, os.FileMode(h.Mode), h.Size)
		default: // symlinks, hardlinks and special files are skipped too
			err = x.skip(tr)
		}
		if err != nil {
			if errors.As(err, &he) {
				return err
			}
			return bad // read error inside the archive
		}
	}
}

func extractZip(file, stage string, strip int) error {
	zr, err := zip.OpenReader(file)
	if err != nil {
		if errors.Is(err, zip.ErrInsecurePath) {
			return herr(422, "unsafe path in archive")
		}
		return herr(422, "invalid zip archive")
	}
	defer zr.Close()
	var declared uint64
	for _, f := range zr.File {
		declared += f.UncompressedSize64
	}
	if declared > uint64(cfg.maxExtract) {
		return herr(413, "archive expands too large")
	}
	x := &extractor{stage: stage, limit: cfg.maxExtract, itemLimit: maxItems}
	for _, f := range zr.File {
		name, ok, err := archiveName(f.Name, strip, false)
		if err != nil {
			return err
		}
		if !ok || f.Mode()&os.ModeSymlink != 0 {
			continue
		}
		if strings.HasSuffix(f.Name, "/") || f.FileInfo().IsDir() {
			if err := x.dir(name); err != nil {
				return err
			}
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return herr(422, "invalid zip: "+err.Error())
		}
		err = x.file(name, rc, f.Mode(), int64(f.UncompressedSize64))
		rc.Close()
		var he *httpError
		if err != nil {
			if errors.As(err, &he) {
				return err
			}
			return herr(422, "invalid zip: "+err.Error())
		}
	}
	return nil
}

// replaceContents fills a hidden staging dir first; only a complete fill replaces the old content
// of dest. The old site is saved as a version, then swapped out by renames only (see swap).
// Files get the time they are unpacked, not the archive's dates: the site answers 304 only for an
// exact Last-Modified match, so a restored page must never look unchanged to a browser's cache.
func replaceContents(dest, reason string, by replacedBy, fill func(stage string) error) error {
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	stage := filepath.Join(dest, tmpName())
	defer os.RemoveAll(stage)
	if err := os.Mkdir(stage, 0o755); err != nil {
		return err
	}
	if err := fill(stage); err != nil {
		return err
	}
	var old string
	err := exclusive(func() error {
		if err := snapshot(reason, by); err != nil {
			return err
		}
		var err error
		old, err = swap(dest, stage)
		return err
	})
	if old != "" {
		go os.RemoveAll(old) // slow part, off the request; a crash leaves it for sweepTmp at startup
	}
	return err
}

// swap moves dest's content into a hidden folder and the staged content into dest, using renames
// only, so the site is empty for milliseconds, not for the time a recursive delete takes. If moving
// the new content fails, the old content is put back. Returns the folder holding the old content.
func swap(dest, stage string) (old string, err error) {
	old = filepath.Join(dest, tmpName())
	if err = os.Mkdir(old, 0o755); err != nil {
		return "", err
	}
	// In-progress files of other requests (temp names) stay where they are.
	names := func(dir string) []string {
		var out []string
		es, _ := os.ReadDir(dir)
		for _, e := range es {
			if !strings.HasPrefix(e.Name(), tmpPrefix) || dir == stage {
				out = append(out, e.Name())
			}
		}
		return out
	}
	var aside, placed []string
	undo := func() {
		for _, n := range placed {
			os.RemoveAll(filepath.Join(dest, n))
		}
		for _, n := range aside {
			os.Rename(filepath.Join(old, n), filepath.Join(dest, n))
		}
	}
	for _, n := range names(dest) {
		if err = os.Rename(filepath.Join(dest, n), filepath.Join(old, n)); err != nil {
			undo()
			return old, err
		}
		aside = append(aside, n)
	}
	for _, n := range names(stage) {
		if err = os.Rename(filepath.Join(stage, n), filepath.Join(dest, n)); err != nil {
			undo()
			return old, err
		}
		placed = append(placed, n)
	}
	return old, nil
}

// restoreVersion replaces the whole site with a saved version. The current site is saved as a
// new version first, so a restore can be undone.
func restoreVersion(id, user string) error {
	file, err := versionFile(id)
	if err != nil {
		return err
	}
	root, err := realRoot()
	if err != nil {
		return err
	}
	return replaceContents(root, "restore", replacedBy{File: id, User: user}, func(stage string) error { return extractTar(file, stage, 0, true) })
}

// extractArchive unpacks an uploaded .zip or .tar.gz (detected by magic bytes) into a folder of the
// site, replacing that folder's content.
//
// name and declared are what the browser says it sent (file name and size, 0 = unknown). The bytes
// received must match the declared size, so a cut-off upload is refused instead of half unpacked.
// user is who uploads it.
func extractArchive(rel string, body io.Reader, strip int, name string, declared int64, user string) error {
	dest, err := resolveSafe(rel)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp("", tmpPrefix)
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	n, err := io.Copy(tmp, io.LimitReader(body, cfg.maxUpload+1))
	tmp.Close()
	if err != nil {
		return err
	}
	if n > cfg.maxUpload {
		return herr(413, "archive too large")
	}
	if declared > 0 && n != declared {
		return herr(400, fmt.Sprintf("upload incomplete: received %d of %d bytes", n, declared))
	}
	name = cleanName(name)
	f, err := os.Open(tmp.Name())
	if err != nil {
		return err
	}
	head := make([]byte, 4)
	f.Read(head)
	f.Close()
	isGz := head[0] == 0x1f && head[1] == 0x8b
	isZip := head[0] == 'P' && head[1] == 'K'
	if !isGz && !isZip {
		return herr(422, "unsupported archive (use .zip or .tar.gz)")
	}
	err = replaceContents(dest, "upload", replacedBy{name, n, user}, func(stage string) error {
		if isGz {
			return extractTar(tmp.Name(), stage, strip, false)
		}
		return extractZip(tmp.Name(), stage, strip)
	})
	if err == nil {
		log.Printf("%s uploaded %q (%d bytes) into /%s", user, name, n, rel)
	}
	return err
}

// cleanName reduces a client-supplied file name to a short printable base name.
func cleanName(s string) string {
	s = filepath.Base(strings.ReplaceAll(s, "\\", "/"))
	s = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return -1
		}
		return r
	}, s)
	if r := []rune(s); len(r) > 200 {
		s = string(r[:200])
	}
	if s == "." || s == "/" {
		return ""
	}
	return s
}

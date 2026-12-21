package main

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// archiveName turns an archive entry name into a clean relative path, dropping `strip` leading
// components. ok is false for entries to skip (the root, the stripped folder itself, macOS metadata).
func archiveName(raw string, strip int) (name string, ok bool, err error) {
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
	if parts[0] == "__MACOSX" || strings.HasPrefix(parts[len(parts)-1], "._") {
		return "", false, nil
	}
	return strings.Join(parts, "/"), true, nil
}

// extractor writes entries into a fresh staging dir and enforces the total size cap.
type extractor struct {
	stage string
	total int64
}

func (x *extractor) target(name string) (string, error) {
	t := filepath.Join(x.stage, filepath.FromSlash(name))
	if !inside(x.stage, t) {
		return "", herr(422, "unsafe path in archive: "+name)
	}
	return t, nil
}

func (x *extractor) dir(name string) error {
	t, err := x.target(name)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(t, 0o755); err != nil {
		return herr(422, "cannot extract "+name)
	}
	return nil
}

func (x *extractor) file(name string, r io.Reader, mode os.FileMode, mtime func(string)) error {
	t, err := x.target(name)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(t), 0o755); err != nil {
		return herr(422, "cannot extract "+name)
	}
	perm := os.FileMode(0o644)
	if mode&0o111 != 0 {
		perm = 0o755
	}
	f, err := os.OpenFile(t, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	if err != nil {
		return herr(422, "cannot extract "+name)
	}
	n, err := io.Copy(f, io.LimitReader(r, cfg.maxExtract-x.total+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	x.total += n
	if x.total > cfg.maxExtract {
		return herr(413, "archive expands too large")
	}
	if mtime != nil {
		mtime(t)
	}
	return err
}

func extractTar(file, stage string, strip int) error {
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
	x := &extractor{stage: stage}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return bad
		}
		name, ok, err := archiveName(h.Name, strip)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		switch h.Typeflag {
		case tar.TypeDir:
			err = x.dir(name)
		case tar.TypeReg:
			mt := h.ModTime
			err = x.file(name, tr, os.FileMode(h.Mode), func(p string) { os.Chtimes(p, mt, mt) })
		default: // symlinks, hardlinks and special files are skipped
		}
		var he *httpError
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
	x := &extractor{stage: stage}
	for _, f := range zr.File {
		name, ok, err := archiveName(f.Name, strip)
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
		err = x.file(name, rc, f.Mode(), nil)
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
// of dest. The old site is saved as a version just before the swap.
func replaceContents(dest string, fill func(stage string) error) error {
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
	return exclusive(func() error {
		if err := snapshot(); err != nil {
			return err
		}
		old, err := os.ReadDir(dest)
		if err != nil {
			return err
		}
		for _, e := range old {
			if e.Name() != filepath.Base(stage) {
				if err := os.RemoveAll(filepath.Join(dest, e.Name())); err != nil {
					return err
				}
			}
		}
		fresh, err := os.ReadDir(stage)
		if err != nil {
			return err
		}
		for _, e := range fresh {
			if err := os.Rename(filepath.Join(stage, e.Name()), filepath.Join(dest, e.Name())); err != nil {
				return err
			}
		}
		return nil
	})
}

// extractArchive unpacks an uploaded .zip or .tar.gz (detected by magic bytes) into a folder of the
// site, replacing that folder's content.
func extractArchive(rel string, body io.Reader, strip int) error {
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
	return replaceContents(dest, func(stage string) error {
		if isGz {
			return extractTar(tmp.Name(), stage, strip)
		}
		return extractZip(tmp.Name(), stage, strip)
	})
}

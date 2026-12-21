package main

import (
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func itoa(n int) string { return strconv.Itoa(n) }

func hostPort(host string, port int) string { return net.JoinHostPort(host, strconv.Itoa(port)) }

func inside(root, p string) bool {
	return p == root || strings.HasPrefix(p, root+string(filepath.Separator))
}

func realRoot() (string, error) { return filepath.EvalSymlinks(cfg.siteDir) }

// resolveSafe maps a user-supplied relative path to an absolute path guaranteed to stay inside the
// site dir (lexically and through any existing symlinks).
func resolveSafe(rel string) (string, error) {
	if strings.ContainsRune(rel, 0) {
		return "", herr(400, "bad path")
	}
	root, err := realRoot()
	if err != nil {
		return "", err
	}
	abs := filepath.Join(root, filepath.FromSlash(rel))
	if !inside(root, abs) {
		return "", herr(400, "path escapes site root")
	}
	probe := abs
	for {
		real, err := filepath.EvalSymlinks(probe)
		if err == nil {
			if !inside(root, real) {
				return "", herr(400, "path escapes site root")
			}
			return abs, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		// A symlink whose target is missing: refuse, a write could land at its target.
		if _, lerr := os.Lstat(probe); lerr == nil {
			return "", herr(400, "path escapes site root")
		}
		up := filepath.Dir(probe)
		if up == probe {
			return "", herr(400, "bad path")
		}
		probe = up
	}
}

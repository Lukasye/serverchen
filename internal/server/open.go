package server

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

var (
	errIsDir   = errors.New("is a directory")
	errOutside = errors.New("outside of the site")
)

// openInSite opens a regular file of the site for reading. The kernel resolves the path below root step by step,
// so a symlink cannot lead out of the site, not even one that is swapped in at the wrong moment.
//
// Anything that is not there or is not a file gives fs.ErrNotExist, except a folder, which gives errIsDir.
func openInSite(root *os.Root, rel string) (*os.File, fs.FileInfo, error) {
	f, err := openRead(root, rel)
	if err != nil && !isMissing(err) {
		// os.Root follows no absolute symlinks, but one that points into the site is fine.
		if rel, err = resolveInSite(root, rel); err == nil {
			f, err = openRead(root, rel)
		}
	}
	if err != nil {
		if isMissing(err) {
			err = fs.ErrNotExist
		}
		return nil, nil, err
	}
	info, err := f.Stat()
	switch {
	case err != nil:
	case info.IsDir():
		err = errIsDir
	case !info.Mode().IsRegular():
		err = fs.ErrNotExist
	default:
		return f, info, nil
	}
	f.Close()
	return nil, nil, err
}

// openRead does not wait for a writer if the file turns out to be a named pipe.
func openRead(root *os.Root, rel string) (*os.File, error) {
	return root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
}

func isMissing(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.ENAMETOOLONG) ||
		errors.Is(err, syscall.ELOOP)
}

// resolveInSite returns rel without symlinks, or errOutside if they lead out of the site.
func resolveInSite(root *os.Root, rel string) (string, error) {
	base, err := filepath.EvalSymlinks(root.Name())
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(filepath.Join(base, rel))
	if err != nil {
		return "", err
	}
	if !inside(base, real) {
		return "", errOutside
	}
	return filepath.Rel(base, real)
}

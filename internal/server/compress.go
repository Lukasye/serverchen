package server

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"strings"
	"sync"
)

// Text files are sent with gzip to browsers that accept it. Each version of a file is compressed once and kept in
// memory, so a small CPU does the work once and not for every visitor.

const (
	minGzipFile  = 1 << 10 // bytes; smaller files gain nothing
	maxGzipFile  = 2 << 20 // larger ones are sent as they are, straight from the disk
	maxGzipCache = 8 << 20 // total size of the compressed files in memory
)

var gzipTypes = map[string]bool{".html": true, ".css": true, ".js": true, ".mjs": true, ".json": true, ".xml": true, ".txt": true, ".svg": true}

type gzipped struct {
	etag string // of the file it was made from
	data []byte // nil: compressing does not make the file smaller
}

// gzipCache holds compressed files by path.
type gzipCache struct {
	mu    sync.Mutex
	files map[string]gzipped
	size  int
	work  sync.Mutex // held while compressing: one file at a time, and never the same one twice
}

var siteGzip = gzipCache{files: map[string]gzipped{}}

func (c *gzipCache) find(name, etag string) (gzipped, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	g, ok := c.files[name]
	return g, ok && g.etag == etag
}

// get returns the compressed content of a file, or nil if the file is better sent as it is.
func (c *gzipCache) get(name, etag string, file io.ReaderAt, size int64) ([]byte, error) {
	if g, ok := c.find(name, etag); ok {
		return g.data, nil
	}
	c.work.Lock()
	defer c.work.Unlock()
	if g, ok := c.find(name, etag); ok {
		return g.data, nil // another request did it in the meantime
	}
	var out bytes.Buffer
	zw := gzip.NewWriter(&out)
	if _, err := io.Copy(zw, io.NewSectionReader(file, 0, size)); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	g := gzipped{etag: etag}
	if int64(out.Len()) < size {
		g.data = bytes.Clone(out.Bytes()) // without the buffer's spare room
	}
	c.put(name, g)
	return g.data, nil
}

func (c *gzipCache) put(name string, g gzipped) {
	const overhead = 200 // of an entry; keeps the number of files without data limited too
	c.mu.Lock()
	defer c.mu.Unlock()
	drop := func(name string) {
		if old, ok := c.files[name]; ok {
			c.size -= len(old.data) + len(name) + overhead
			delete(c.files, name)
		}
	}
	drop(name)
	c.files[name] = g
	c.size += len(g.data) + len(name) + overhead
	for other := range c.files { // in random order
		if c.size <= maxGzipCache {
			break
		}
		if other != name {
			drop(other)
		}
	}
}

// acceptsGzip reads the Accept-Encoding header. "gzip;q=0" means no.
func acceptsGzip(r *http.Request) bool {
	for _, header := range r.Header.Values("Accept-Encoding") {
		for part := range strings.SplitSeq(header, ",") {
			name, params, _ := strings.Cut(part, ";")
			if strings.EqualFold(strings.TrimSpace(name), "gzip") {
				q, isQ := strings.CutPrefix(strings.ReplaceAll(strings.ToLower(params), " ", ""), "q=")
				return !isQ || strings.Trim(q, "0.") != ""
			}
		}
	}
	return false
}

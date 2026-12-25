package devserver

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type fileCacheEntry struct {
	size    int64
	modTime time.Time
	sum     [32]byte
}

// treeHasher fingerprints a project tree while caching SHA-256 digests keyed
// by (relative path, size, modTime) so idle polling avoids re-reading unchanged
// files from disk. Files modified within the last 2 seconds are always re-hashed
// to catch same-size writes within coarse filesystem timestamp granularity.
type treeHasher struct {
	cache    map[string]fileCacheEntry
	seen     map[string]struct{}
	fileHash hash.Hash
	copyBuf  [32 * 1024]byte
}

func newTreeHasher() *treeHasher {
	return &treeHasher{
		cache:    map[string]fileCacheEntry{},
		seen:     map[string]struct{}{},
		fileHash: sha256.New(),
	}
}

func (h *treeHasher) changes(root string) ([]string, error) {
	clear(h.seen)
	now := time.Now()
	var changed []string
	var sumBuf [32]byte
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if path != root && errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if path == root {
			return nil
		}
		name := d.Name()
		if strings.HasPrefix(name, ".") && (d.IsDir() || path != filepath.Join(root, ".env")) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if path == filepath.Join(root, "docs") || name == "bin" || name == "dist" || name == "node_modules" || name == "vendor" {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("development watch does not support symlink %s", path)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if strings.HasSuffix(name, "_test.go") || strings.HasSuffix(name, ".md") {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		info, err := d.Info()
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		h.seen[rel] = struct{}{}
		entry, ok := h.cache[rel]
		if !ok || entry.size != info.Size() || !entry.modTime.Equal(info.ModTime()) || now.Sub(info.ModTime()) < 2*time.Second {
			f, err := os.Open(path)
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					delete(h.seen, rel)
					return nil
				}
				return err
			}
			h.fileHash.Reset()
			_, readErr := io.CopyBuffer(h.fileHash, f, h.copyBuf[:])
			closeErr := f.Close()
			if readErr != nil {
				return readErr
			}
			if closeErr != nil {
				return closeErr
			}
			h.fileHash.Sum(sumBuf[:0])
			entry = fileCacheEntry{size: info.Size(), modTime: info.ModTime(), sum: sumBuf}
			if !ok || h.cache[rel].sum != entry.sum {
				changed = append(changed, rel)
			}
			h.cache[rel] = entry
		}
		return nil
	})
	for k := range h.cache {
		if _, ok := h.seen[k]; !ok {
			changed = append(changed, k)
			delete(h.cache, k)
		}
	}
	return changed, err
}

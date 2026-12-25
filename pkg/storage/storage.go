// Package storage stores bounded content under application-generated keys.
package storage

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Store saves, reads and removes objects under validated keys. Open and Delete
// report a missing object with an error matching fs.ErrNotExist where the
// backend can tell.
type Store interface {
	Put(context.Context, string, io.Reader) error
	Open(context.Context, string) (io.ReadCloser, error)
	Delete(context.Context, string) error
}

// MaxKeyBytes bounds a key, matching the S3 object-name limit.
const MaxKeyBytes = 1024

// ValidateKey accepts relative, slash-separated keys such as
// "avatars/2026/11/a1b2.png". It rejects empty keys, leading or trailing
// slashes, empty segments, segments starting with a dot (including "." and
// ".."), segments with leading or trailing spaces, backslashes, control
// characters, invalid UTF-8, and characters that are unsafe in file names or
// URLs (: * ? " < > | # %). Keys must still come from the application, never
// directly from a client file name.
func ValidateKey(key string) error {
	if key == "" || len(key) > MaxKeyBytes || !utf8.ValidString(key) {
		return fmt.Errorf("storage key must be 1-%d bytes of UTF-8", MaxKeyBytes)
	}
	for _, segment := range strings.Split(key, "/") {
		if segment == "" || len(segment) > 255 {
			return fmt.Errorf("storage key must be relative with 1-255 byte segments")
		}
		if segment[0] == '.' {
			return fmt.Errorf("storage key segments must not start with a dot")
		}
		if strings.TrimSpace(segment) != segment {
			return fmt.Errorf("storage key segments must not start or end with spaces")
		}
		for _, r := range segment {
			if unicode.IsControl(r) || strings.ContainsRune(`\:*?"<>|#%`, r) {
				return fmt.Errorf("storage key contains a forbidden character")
			}
		}
	}
	return nil
}

// Local stores objects in a directory confined with os.Root. Nested keys
// create subdirectories on demand.
type Local struct {
	root     *os.Root
	maxBytes int64
	// BaseURL, when set before use, is the URL prefix where the directory is
	// served (for example "/media/" or "https://cdn.example.com/media/").
	// URL then returns BaseURL joined with the escaped key.
	BaseURL string
}

func NewLocal(directory string, maxBytes int64) (*Local, error) {
	if maxBytes <= 0 {
		return nil, fmt.Errorf("positive upload limit required")
	}
	if e := os.MkdirAll(directory, 0700); e != nil {
		return nil, e
	}
	root, e := os.OpenRoot(directory)
	if e != nil {
		return nil, e
	}
	return &Local{root: root, maxBytes: maxBytes}, nil
}
func (s *Local) Close() error { return s.root.Close() }
func (s *Local) Put(ctx context.Context, key string, r io.Reader) error {
	if e := ValidateKey(key); e != nil {
		return e
	}
	if e := ctx.Err(); e != nil {
		return e
	}
	var random [16]byte
	if _, e := rand.Read(random[:]); e != nil {
		return e
	}
	// Keys cannot start with a dot, so temporary names never collide with them.
	name := ".upload-" + hex.EncodeToString(random[:])
	f, e := s.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		return e
	}

	defer s.root.Remove(name)
	n, e := io.Copy(f, io.LimitReader(contextReader{ctx, r}, s.maxBytes+1))
	closeErr := f.Close()
	if e != nil {
		return e
	}
	if closeErr != nil {
		return closeErr
	}
	if n > s.maxBytes {
		return fmt.Errorf("upload exceeds size limit")
	}
	if dir := path.Dir(key); dir != "." {
		if e := s.root.MkdirAll(dir, 0700); e != nil {
			return e
		}
	}
	return s.root.Rename(name, key)
}
func (s *Local) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	if e := ValidateKey(key); e != nil {
		return nil, e
	}
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	f, e := s.root.Open(key)
	if e != nil {
		return nil, e
	}
	info, e := f.Stat()
	if e == nil && !info.Mode().IsRegular() {
		e = &fs.PathError{Op: "open", Path: key, Err: fs.ErrNotExist}
	}
	if e != nil {
		f.Close()
		return nil, e
	}
	return f, nil
}
func (s *Local) Delete(ctx context.Context, key string) error {
	if e := ValidateKey(key); e != nil {
		return e
	}
	if e := ctx.Err(); e != nil {
		return e
	}
	info, e := s.root.Lstat(key)
	if e != nil {
		return e
	}
	if !info.Mode().IsRegular() {
		return &fs.PathError{Op: "remove", Path: key, Err: fs.ErrNotExist}
	}
	return s.root.Remove(key)
}

// URL returns BaseURL joined with the escaped key, or ErrNoURL when BaseURL is
// empty. Signing options do not apply to local files; serving them, and any
// authorization, is the application's job.
func (s *Local) URL(ctx context.Context, key string, _ URLOptions) (string, error) {
	if e := ValidateKey(key); e != nil {
		return "", e
	}
	if e := ctx.Err(); e != nil {
		return "", e
	}
	if s.BaseURL == "" {
		return "", ErrNoURL
	}
	return JoinURL(s.BaseURL, key), nil
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if e := r.ctx.Err(); e != nil {
		return 0, e
	}
	return r.r.Read(p)
}

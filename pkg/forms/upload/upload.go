// Package upload parses bounded multipart forms and coordinates file storage
// with explicit application persistence. Files never use client-supplied keys.
package upload

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/cicadalabsmv/cicadel/pkg/middleware/bodylimit"
	"github.com/cicadalabsmv/cicadel/pkg/storage"
)

type Field struct {
	Name                   string
	MaxBytes               int64
	Required, AllowClear   bool
	MediaTypes, Extensions []string
	ExistingKey            string
	// KeyPrefix places new objects under a nested key prefix, for example
	// "avatars/2026" stores "avatars/2026/<random>". It must be a valid key.
	KeyPrefix string
}
type Config struct {
	MaxBytes  int64
	MaxFields int
	Fields    []Field
}
type Stored struct {
	Key, Name, MediaType string
	Size                 int64
}

const maxBatchMemoryBytes = 64 << 10

type file struct {
	path   string
	data   []byte
	stored Stored
}
type Batch struct {
	Values       url.Values
	fields       []Field
	files        map[string]file
	clear        map[string]bool
	closed, used bool
}

// Errors are safe field messages; the empty key is form-wide.
type Errors map[string]string

func (e Errors) Error() string { return "upload validation failed" }

// CleanupError explicitly reports objects requiring retry. Committed distinguishes
// cleanup of replaced objects after success from compensation after failure.
type CleanupError struct {
	Committed bool
	Keys      []string
	Err       error
}

func (e *CleanupError) Error() string { return "file cleanup requires retry" }
func (e *CleanupError) Unwrap() error { return e.Err }

func Parse(w http.ResponseWriter, r *http.Request, c Config) (batch *Batch, err error) {
	if c.MaxBytes <= 0 {
		return nil, fmt.Errorf("positive total upload limit required")
	}
	if c.MaxFields == 0 {
		c.MaxFields = 64
	}
	if c.MaxFields < 1 {
		return nil, fmt.Errorf("positive field limit required")
	}
	byName := map[string]Field{}
	for _, f := range c.Fields {
		if f.Name == "" || f.MaxBytes < 1 || f.MaxBytes >= 1<<63-1 || f.MaxBytes > c.MaxBytes {
			return nil, fmt.Errorf("invalid upload field")
		}
		if _, ok := byName[f.Name]; ok {
			return nil, fmt.Errorf("duplicate upload field")
		}
		if f.ExistingKey != "" {
			if e := storage.ValidateKey(f.ExistingKey); e != nil {
				return nil, e
			}
		}
		if f.KeyPrefix != "" {
			if e := storage.ValidateKey(f.KeyPrefix); e != nil {
				return nil, e
			}
		}
		byName[f.Name] = f
	}
	b := &Batch{Values: url.Values{}, fields: append([]Field(nil), c.Fields...), files: map[string]file{}, clear: map[string]bool{}}
	defer func() {
		if err != nil {
			err = errors.Join(err, b.Close())
		}
	}()
	// The upload's total limit replaces the application's default body limit
	// for this request (settings.MaxBodyBytes), so upload routes can accept
	// larger bodies while other routes stay small.
	if e := bodylimit.Set(w, r, c.MaxBytes); e != nil {
		return nil, fmt.Errorf("upload body limit: %w", e)
	}
	reader, e := r.MultipartReader()
	if e != nil {
		return nil, Errors{"": "Submit a multipart form."}
	}
	seenFiles := make(map[string]bool, len(byName))
	parts := 0
	var memUsed int64
	for {
		part, e := reader.NextPart()
		if e == io.EOF {
			break
		}
		if e != nil {
			return nil, Errors{"": "Invalid or oversized upload."}
		}
		parts++
		if parts > c.MaxFields+len(c.Fields) {
			part.Close()
			return nil, Errors{"": "Too many form fields."}
		}
		name := part.FormName()
		filename := part.FileName()
		if filename == "" {
			data, e := io.ReadAll(io.LimitReader(part, 65537))
			part.Close()
			if e != nil || len(data) > 65536 {
				return nil, Errors{name: "Field is too large."}
			}
			if _, fileField := byName[name]; fileField {
				// Browsers send an empty part for an unselected file. Keep
				// it out of Values and reject ambiguous duplicate parts.
				if len(data) != 0 || seenFiles[name] {
					return nil, Errors{name: "Submit one file."}
				}
				seenFiles[name] = true
				continue
			}
			b.Values.Add(name, string(data))
			continue
		}
		f, ok := byName[name]
		if !ok {
			part.Close()
			return nil, Errors{name: "Unexpected file field."}
		}
		if seenFiles[name] {
			part.Close()
			return nil, Errors{name: "Submit one file."}
		}
		seenFiles[name] = true
		// Validate filename and extension before reading the part body or
		// touching disk.
		original := filepath.Base(strings.ReplaceAll(filename, "\\", "/"))
		if len(original) > 255 || !utf8.ValidString(original) || original == "." || original == ".." ||
			strings.ContainsAny(original, "/\\\u2028\u2029") || strings.IndexFunc(original, unicode.IsControl) >= 0 {
			part.Close()
			return nil, Errors{name: "Invalid filename."}
		}
		ext := strings.ToLower(filepath.Ext(original))
		if len(f.Extensions) > 0 && !slices.Contains(f.Extensions, ext) {
			part.Close()
			return nil, Errors{name: "File extension is not allowed."}
		}
		// Sniff the first 512 bytes in memory before creating any temp file.
		var head [512]byte
		sniffCap := int64(len(head))
		if f.MaxBytes+1 < sniffCap {
			sniffCap = f.MaxBytes + 1
		}
		n, readErr := io.ReadFull(part, head[:sniffCap])
		if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
			part.Close()
			return nil, readErr
		}
		if int64(n) > f.MaxBytes {
			part.Close()
			return nil, Errors{name: "File exceeds its size limit."}
		}
		media, _, _ := mime.ParseMediaType(http.DetectContentType(head[:n]))
		if len(f.MediaTypes) > 0 && !slices.Contains(f.MediaTypes, media) {
			part.Close()
			return nil, Errors{name: "File content type is not allowed."}
		}

		reachedEOF := errors.Is(readErr, io.EOF) || errors.Is(readErr, io.ErrUnexpectedEOF)
		memBudget := maxBatchMemoryBytes - memUsed
		if reachedEOF && int64(n) <= memBudget {
			part.Close()
			buf := append([]byte(nil), head[:n]...)
			memUsed += int64(len(buf))
			b.files[name] = file{data: buf, stored: Stored{Name: original, MediaType: media, Size: int64(n)}}
			continue
		}
		// Try reading small remaining payloads into memory within the bounded
		// per-batch budget before spilling to a temp file.
		var inMem []byte
		if !reachedEOF && memBudget > int64(n) {
			memLimit := memBudget
			if f.MaxBytes+1 < memLimit {
				memLimit = f.MaxBytes + 1
			}
			extraCap := memLimit - int64(n)
			var memBuf bytes.Buffer
			memBuf.Write(head[:n])
			copied, copyErr := io.Copy(&memBuf, io.LimitReader(part, extraCap+1))
			if copyErr != nil {
				part.Close()
				return nil, copyErr
			}
			total := int64(n) + copied
			if total > f.MaxBytes {
				part.Close()
				return nil, Errors{name: "File exceeds its size limit."}
			}
			if copied <= extraCap {
				part.Close()
				memUsed += total
				b.files[name] = file{data: memBuf.Bytes(), stored: Stored{Name: original, MediaType: media, Size: total}}
				continue
			}
			inMem = memBuf.Bytes()
		}

		temp, e := os.CreateTemp("", "cicadel-form-upload-*")
		if e != nil {
			part.Close()
			return nil, e
		}
		b.files[name] = file{path: temp.Name()}
		prefix := head[:n]
		if inMem != nil {
			prefix = inMem
		}
		var size int64
		written, writeErr := temp.Write(prefix)
		size = int64(written)
		if writeErr == nil && !reachedEOF {
			remaining := f.MaxBytes - size
			copied, copyErr := io.Copy(temp, io.LimitReader(part, remaining+1))
			size += copied
			writeErr = copyErr
		}
		part.Close()
		closeErr := temp.Close()
		if writeErr != nil {
			return nil, writeErr
		}
		if closeErr != nil {
			return nil, closeErr
		}
		if size > f.MaxBytes {
			return nil, Errors{name: "File exceeds its size limit."}
		}
		b.files[name] = file{path: temp.Name(), stored: Stored{Name: original, MediaType: media, Size: size}}
	}
	for _, f := range c.Fields {
		v := b.Values[f.Name+"_clear"]
		if len(v) > 1 {
			return nil, Errors{f.Name: "Submit one clear value."}
		}
		flag := ""
		if len(v) == 1 {
			flag = v[0]
		}
		switch flag {
		case "", "false", "0":
		case "true", "on", "1":
			b.clear[f.Name] = true
		default:
			return nil, Errors{f.Name: "Invalid clear value."}
		}
		if b.clear[f.Name] && !f.AllowClear {
			return nil, Errors{f.Name: "Removing this file is disabled."}
		}
		_, newFile := b.files[f.Name]
		if newFile && b.clear[f.Name] {
			return nil, Errors{f.Name: "Choose replacement or removal."}
		}
		if f.Required && !newFile && (f.ExistingKey == "" || b.clear[f.Name]) {
			return nil, Errors{f.Name: "This file is required."}
		}
	}
	return b, nil
}
func (b *Batch) Close() error {
	if b.closed {
		return nil
	}
	b.closed = true
	var result error
	for _, f := range b.files {
		if f.path == "" {
			continue
		}
		if err := os.Remove(f.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			result = errors.Join(result, err)
		}
	}
	return result
}

// runStorage returns results for the attempted prefix in field order. Stop
// assigning puts on failure, but always join in-flight work before cleanup.
// Deletes must attempt every key even when another delete fails.
func runStorage(n int, stopOnError bool, work func(int) error) []error {
	if n == 0 {
		return nil
	}
	if n == 1 {
		return []error{work(0)}
	}
	errs := make([]error, n)
	var mu sync.Mutex
	var wg sync.WaitGroup
	next := 0
	stopped := false
	for range min(n, 4) {
		wg.Go(func() {
			for {
				mu.Lock()
				if stopped || next == n {
					mu.Unlock()
					return
				}
				i := next
				next++
				mu.Unlock()
				errs[i] = work(i)
				if stopOnError && errs[i] != nil {
					mu.Lock()
					stopped = true
					mu.Unlock()
					return
				}
			}
		})
	}
	wg.Wait()
	return errs[:next]
}

func (f file) put(ctx context.Context, store storage.Store, key string) error {
	if f.path == "" {
		return store.Put(ctx, key, bytes.NewReader(f.data))
	}
	content, err := os.Open(f.path)
	if err != nil {
		return err
	}
	defer content.Close()
	return store.Put(ctx, key, content)
}

func cleanup(ctx context.Context, store storage.Store, keys []string, committed bool, cause error) error {
	if len(keys) == 0 {
		return cause
	}
	cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	failed := []string{}
	errs := runStorage(len(keys), false, func(i int) error {
		return store.Delete(cleanCtx, keys[i])
	})
	for i, e := range errs {
		if e != nil && !errors.Is(e, os.ErrNotExist) {
			failed = append(failed, keys[i])
			cause = errors.Join(cause, e)
		}
	}
	if len(failed) > 0 {
		return &CleanupError{committed, failed, cause}
	}
	return cause
}

// Save stores new files, calls persist, then deletes replaced/cleared old objects.
// The store must support concurrent calls (up to four per batch).
// persist must commit its database transaction before returning nil. On failure,
// new objects are removed and old objects retained. Call once, then defer Close.
func (b *Batch) Save(ctx context.Context, store storage.Store, persist func(map[string]Stored) error) (map[string]Stored, error) {
	if b.closed || b.used || store == nil || persist == nil {
		return nil, fmt.Errorf("upload batch is closed, used or missing dependencies")
	}
	b.used = true
	saved := map[string]Stored{}
	var newKeys, oldKeys []string
	var uploads []file
	for _, f := range b.fields {
		saved[f.Name] = Stored{Key: f.ExistingKey}
		if b.clear[f.Name] {
			saved[f.Name] = Stored{}
			if f.ExistingKey != "" {
				oldKeys = append(oldKeys, f.ExistingKey)
			}
			continue
		}
		incoming, ok := b.files[f.Name]
		if !ok {
			continue
		}
		var random [24]byte
		if _, err := rand.Read(random[:]); err != nil {
			return nil, err
		}
		key := hex.EncodeToString(random[:])
		if f.KeyPrefix != "" {
			key = f.KeyPrefix + "/" + key
		}
		newKeys = append(newKeys, key)
		uploads = append(uploads, incoming)
		stored := incoming.stored
		stored.Key = key
		saved[f.Name] = stored
		if f.ExistingKey != "" {
			oldKeys = append(oldKeys, f.ExistingKey)
		}
	}
	errs := runStorage(len(uploads), true, func(i int) error {
		return uploads[i].put(ctx, store, newKeys[i])
	})
	for _, err := range errs {
		if err != nil {
			// A failed Put may already have created its object.
			return nil, cleanup(ctx, store, newKeys[:len(errs)], false, err)
		}
	}
	copy := map[string]Stored{}
	for k, v := range saved {
		copy[k] = v
	}
	if err := persist(copy); err != nil {
		return nil, cleanup(ctx, store, newKeys, false, err)
	}
	// Do not remove an old object still referenced by another unchanged field.
	retained := map[string]bool{}
	for _, s := range saved {
		retained[s.Key] = true
	}
	remove := []string{}
	for _, key := range oldKeys {
		if !retained[key] && !slices.Contains(remove, key) {
			remove = append(remove, key)
		}
	}
	return saved, cleanup(ctx, store, remove, true, nil)
}

// ValidateContent permits applications to inspect a parsed file before storage.
// The callback gets a bounded seekable reader and immutable metadata, not a temp path.
func (b *Batch) ValidateContent(name string, check func(io.Reader, Stored) error) error {
	if b.closed || check == nil {
		return fmt.Errorf("batch closed or missing validator")
	}
	f, ok := b.files[name]
	if !ok {
		return nil
	}
	if f.path == "" {
		return check(bytes.NewReader(f.data), f.stored)
	}
	r, err := os.Open(f.path)
	if err != nil {
		return err
	}
	defer r.Close()
	return check(io.NewSectionReader(r, 0, f.stored.Size), f.stored)
}

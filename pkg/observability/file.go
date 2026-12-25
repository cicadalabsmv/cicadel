package observability

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"strconv"
	"sync"
)

// RotatingFile serializes writes, flushes and rotation for one log path.
// Use one writer per path in one process. Use stdout collection for replicas.
type RotatingFile struct {
	mu      sync.Mutex
	path    string
	max     int64
	backups int
	file    *os.File
	buf     *bufio.Writer
	size    int64 // includes buffered bytes
	closed  bool
}

// OpenRotatingFile opens an append-only log. Each successful Write passes
// the data to the OS before returning, without calling Sync. Rotation keeps
// numbered backups with .1 holding the most recently rotated log.
func OpenRotatingFile(path string, maxBytes int64, backups int) (*RotatingFile, error) {
	if path == "" || maxBytes <= 0 || backups < 1 {
		return nil, fmt.Errorf("log file requires a path, positive maximum bytes and at least one backup")
	}
	f := &RotatingFile{path: path, max: maxBytes, backups: backups}
	if err := f.openExisting(); err != nil {
		return nil, err
	}
	return f, nil
}

// OpenBufferedRotatingFile batches writes in a buffer of bufferBytes bytes.
// Writes can return before reaching the OS. Pending data can be lost on a
// crash. The buffer drains as space is needed and on rotation, Flush and
// Close. There is no timer. Check Flush and Close for deferred write errors.
func OpenBufferedRotatingFile(path string, maxBytes int64, backups, bufferBytes int) (*RotatingFile, error) {
	if bufferBytes <= 0 {
		return nil, fmt.Errorf("log buffer size must be positive")
	}
	f, err := OpenRotatingFile(path, maxBytes, backups)
	if err != nil {
		return nil, err
	}
	f.buf = bufio.NewWriterSize(f.file, bufferBytes)
	return f, nil
}

func (f *RotatingFile) open() error {
	file, err := os.OpenFile(f.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	f.file = file
	f.size = 0
	if f.buf != nil {
		f.buf.Reset(file)
	}
	return nil
}

// At startup or after a failed rotation the active log may already have data.
func (f *RotatingFile) openExisting() error {
	if err := f.open(); err != nil {
		return err
	}
	info, err := f.file.Stat()
	if err != nil {
		_ = f.file.Close()
		f.file = nil
		return err
	}
	f.size = info.Size()
	return nil
}

// Write rotates between records. A single write can exceed the size limit.
func (f *RotatingFile) Write(data []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return 0, os.ErrClosed
	}
	if f.file == nil {
		if err := f.openExisting(); err != nil {
			return 0, err
		}
	}
	if f.size > 0 && int64(len(data)) > f.max-f.size {
		if err := f.rotate(); err != nil {
			return 0, err
		}
	}
	var n int
	var err error
	if f.buf != nil {
		n, err = f.buf.Write(data)
	} else {
		n, err = f.file.Write(data)
	}
	f.size += int64(n)
	return n, err
}

// Flush passes buffered data to the OS without calling Sync. It is a no-op
// for an open, unbuffered file. After a buffer error, subsequent writes and
// flushes return that error until the writer is closed.
func (f *RotatingFile) Flush() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return os.ErrClosed
	}
	return f.flush()
}

func (f *RotatingFile) flush() error {
	if f.buf != nil {
		return f.buf.Flush()
	}
	return nil
}

func (f *RotatingFile) rotate() error {
	if err := f.flush(); err != nil {
		return err
	}
	err := f.file.Close()
	f.file = nil
	if err != nil {
		return err
	}

	// Rename replaces the oldest backup directly. Only a gap immediately
	// before it leaves an expired file to remove. Keep the whole chain
	// under mu so concurrent rotations cannot reuse the same indices.
	dst := f.path + "." + strconv.Itoa(f.backups)
	for i := f.backups - 1; i >= 1; i-- {
		src := f.path + "." + strconv.Itoa(i)
		err := os.Rename(src, dst)
		if i == f.backups-1 && errors.Is(err, os.ErrNotExist) {
			err = os.Remove(dst)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		dst = src
	}
	if err := os.Rename(f.path, dst); err != nil {
		return err
	}
	return f.open()
}

// Close flushes pending writes and closes the file even if flushing fails.
// Subsequent calls return nil.
func (f *RotatingFile) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return nil
	}
	f.closed = true
	if f.file == nil {
		return nil
	}
	if err := f.flush(); err != nil {
		return errors.Join(err, f.file.Close())
	}
	return f.file.Close()
}

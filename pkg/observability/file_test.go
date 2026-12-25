package observability

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

func readLog(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func requireClosedLog(t *testing.T, file *os.File) {
	t.Helper()
	if _, err := file.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("Stat after close = %v, want os.ErrClosed", err)
	}
}

func TestRotatingFileConcurrentBackups(t *testing.T) {
	const workers, batches, backups = 16, 12, 4
	const maxBytes = int64(workers * len("00:00\n"))
	for _, buffer := range []int{0, 17, 1024} {
		t.Run(fmt.Sprintf("buffer=%d", buffer), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "http.log")
			var f *RotatingFile
			var err error
			if buffer == 0 {
				f, err = OpenRotatingFile(path, maxBytes, backups)
			} else {
				f, err = OpenBufferedRotatingFile(path, maxBytes, backups, buffer)
			}
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()

			// Each concurrent batch exactly fills a file. The first writer
			// of the next batch must rotate once, regardless of scheduling.
			for batch := range batches {
				prev := f.file
				var wg sync.WaitGroup
				start := make(chan struct{})
				wg.Go(func() {
					<-start
					if err := f.Flush(); err != nil {
						t.Error(err)
					}
				})
				for worker := range workers {
					wg.Go(func() {
						record := fmt.Sprintf("%02d:%02d\n", batch, worker)
						<-start
						if n, err := f.Write([]byte(record)); n != len(record) || err != nil {
							t.Errorf("Write(%q) = %d, %v", record, n, err)
						}
					})
				}
				close(start)
				wg.Wait()
				if batch > 0 {
					requireClosedLog(t, prev)
				}
			}
			last := f.file
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			requireClosedLog(t, last)
			for i := 0; i <= backups; i++ {
				name := path
				if i > 0 {
					name += fmt.Sprintf(".%d", i)
				}
				got := strings.Split(readLog(t, name), "\n")
				slices.Sort(got)
				want := []string{""} // trailing newline
				for worker := range workers {
					want = append(want, fmt.Sprintf("%02d:%02d", batches-1-i, worker))
				}
				if !slices.Equal(got, want) {
					t.Fatalf("backup %d records = %q, want %q", i, got, want)
				}
			}
			if _, err := os.Stat(path + ".5"); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unexpected fifth backup: %v", err)
			}
		})
	}
}

func TestRotatingFileVisibilityAndBoundaries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.log")
	if _, err := OpenBufferedRotatingFile(path, 4, 1, 0); err == nil {
		t.Fatal("accepted zero buffer size")
	}
	syncFile, err := OpenRotatingFile(path, 4, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := syncFile.Write([]byte("ab")); err != nil {
		t.Fatal(err)
	}
	if got := readLog(t, path); got != "ab" {
		t.Fatalf("before Flush = %q", got)
	}
	if err := syncFile.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := syncFile.Close(); err != nil {
		t.Fatal(err)
	}

	f, err := OpenBufferedRotatingFile(path, 4, 1, 8)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write([]byte("cd")); err != nil {
		t.Fatal(err)
	}
	if got := readLog(t, path); got != "ab" {
		t.Fatalf("before buffered Flush = %q", got)
	}
	if err := f.Flush(); err != nil {
		t.Fatal(err)
	}
	if got := readLog(t, path); got != "abcd" {
		t.Fatalf("after Flush = %q", got)
	}
	if _, err := f.Write([]byte("oversized")); err != nil {
		t.Fatal(err)
	}
	if got := readLog(t, path+".1"); got != "abcd" {
		t.Fatalf("first backup = %q", got)
	}
	if _, err := f.Write([]byte("last")); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if got := readLog(t, path+".1"); got != "oversized" {
		t.Fatalf("replaced backup = %q", got)
	}
	if got := readLog(t, path); got != "last" {
		t.Fatalf("after Close = %q", got)
	}
	if err := f.Flush(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("Flush after Close = %v", err)
	}
	if n, err := f.Write(nil); n != 0 || !errors.Is(err, os.ErrClosed) {
		t.Fatalf("Write after Close = %d, %v", n, err)
	}
}

func TestRotatingFileRetryWithSparseBackups(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.log")
	// Block replacement of the oldest backup with a nonempty directory.
	if err := os.Mkdir(path+".3", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path+".3", "block"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	f, err := OpenBufferedRotatingFile(path, 3, 3, 32)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write([]byte("old")); err != nil {
		t.Fatal(err)
	}
	prev := f.file
	if n, err := f.Write([]byte("new")); n != 0 || err == nil {
		t.Fatalf("blocked rotation = %d, %v", n, err)
	}
	requireClosedLog(t, prev)
	if err := os.RemoveAll(path + ".3"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".3", []byte("expired"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("new")); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if got := readLog(t, path+".1"); got != "old" {
		t.Fatalf("previous log = %q", got)
	}
	if got := readLog(t, path); got != "new" {
		t.Fatalf("retried log = %q", got)
	}
	if _, err := os.Stat(path + ".3"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expired backup: %v", err)
	}
}

func TestRotatingFileFlushFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.log")
	f, err := OpenBufferedRotatingFile(path, 3, 1, 32)
	if err != nil {
		t.Fatal(err)
	}
	file := f.file
	f.buf.Reset(brokenOutput{})
	if _, err := f.Write([]byte("abc")); err != nil {
		t.Fatal(err)
	}
	if n, err := f.Write([]byte("d")); n != 0 || !errors.Is(err, os.ErrPermission) {
		t.Fatalf("rotation flush = %d, %v", n, err)
	}
	if err := f.Flush(); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("Flush = %v", err)
	}
	if err := f.Close(); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("Close = %v", err)
	}
	requireClosedLog(t, file)
	if err := f.Close(); err != nil {
		t.Fatalf("second Close = %v", err)
	}
	if _, err := os.Stat(path + ".1"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("rotated after failed flush: %v", err)
	}
}

func TestRotatingFileCloseBothErrors(t *testing.T) {
	f, err := OpenBufferedRotatingFile(filepath.Join(t.TempDir(), "app.log"), 32, 1, 32)
	if err != nil {
		t.Fatal(err)
	}
	f.buf.Reset(brokenOutput{})
	if _, err := f.Write([]byte("abc")); err != nil {
		t.Fatal(err)
	}
	if err := f.file.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); !errors.Is(err, os.ErrPermission) || !errors.Is(err, os.ErrClosed) {
		t.Fatalf("Close = %v, want both flush and close errors", err)
	}
}

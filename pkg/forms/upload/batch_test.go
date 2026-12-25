package upload

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/storage"
)

func multiBatch(n int) *Batch {
	batch := &Batch{files: map[string]file{}}
	for i := range n {
		name := strconv.Itoa(i)
		batch.fields = append(batch.fields, Field{Name: name, KeyPrefix: name, ExistingKey: "old/" + name})
		batch.files[name] = file{data: []byte(name), stored: Stored{Name: name}}
	}
	return batch
}

type latencyStore struct{ storage.Store }

func (latencyStore) Put(_ context.Context, _ string, r io.Reader) error {
	time.Sleep(50 * time.Millisecond)
	_, err := io.Copy(io.Discard, r)
	return err
}

func (latencyStore) Delete(context.Context, string) error {
	time.Sleep(50 * time.Millisecond)
	return nil
}

func BenchmarkBatchSaveRTT(b *testing.B) {
	for _, outcome := range []string{"new", "replace", "rollback"} {
		b.Run(outcome, func(b *testing.B) {
			var failure error
			if outcome == "rollback" {
				failure = errors.New("rollback")
			}
			for b.Loop() {
				batch := multiBatch(8)
				if outcome == "new" {
					for i := range batch.fields {
						batch.fields[i].ExistingKey = ""
					}
				}
				_, err := batch.Save(b.Context(), latencyStore{}, func(map[string]Stored) error { return failure })
				if err != failure {
					b.Fatalf("got %v, want %v", err, failure)
				}
			}
		})
	}
}

type concurrentStore struct {
	storage.Store
	mu                          sync.Mutex
	active, peakPut, peakDelete int
	puts, deletes               []string
	put                         func(string) error
	del                         func(string) error
}

func (s *concurrentStore) Put(_ context.Context, key string, r io.Reader) error {
	s.mu.Lock()
	s.active++
	s.peakPut = max(s.peakPut, s.active)
	s.puts = append(s.puts, key)
	s.mu.Unlock()
	defer func() { s.mu.Lock(); s.active--; s.mu.Unlock() }()
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	if !strings.HasPrefix(key, string(data)+"/") {
		return errors.New("wrong reader")
	}
	return s.put(key)
}

func (s *concurrentStore) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	s.active++
	s.peakDelete = max(s.peakDelete, s.active)
	s.deletes = append(s.deletes, key)
	s.mu.Unlock()
	defer func() { s.mu.Lock(); s.active--; s.mu.Unlock() }()
	return s.del(key)
}

func TestBatchParallelFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		first, second, cleanupErr := errors.New("first"), errors.New("second"), errors.New("delete")
		store := &concurrentStore{
			put: func(key string) error {
				if strings.HasPrefix(key, "1/") {
					time.Sleep(time.Second)
					return second
				}
				time.Sleep(2 * time.Second)
				if strings.HasPrefix(key, "0/") {
					return first
				}
				return nil
			},
			del: func(key string) error {
				time.Sleep(time.Second)
				if strings.HasPrefix(key, "2/") {
					return os.ErrNotExist
				}
				return cleanupErr
			},
		}
		saved, err := multiBatch(8).Save(t.Context(), store, func(map[string]Stored) error { t.Fatal("persist called"); return nil })
		var cleanup *CleanupError
		if saved != nil || !errors.As(err, &cleanup) || cleanup.Committed || !errors.Is(err, first) || errors.Is(err, second) || !errors.Is(err, cleanupErr) {
			t.Fatalf("unexpected error: %#v", err)
		}
		slices.Sort(store.puts)
		slices.Sort(store.deletes)
		if len(store.puts) != 4 || !slices.Equal(store.puts, store.deletes) || store.peakPut != 4 || store.peakDelete != 4 {
			t.Fatalf("incomplete compensation: %+v", store)
		}
		if !slices.Equal(cleanup.Keys, []string{store.puts[0], store.puts[1], store.puts[3]}) {
			t.Fatal(cleanup.Keys)
		}
	})
}

func TestBatchParallelCleanup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		store := &concurrentStore{
			put: func(string) error { time.Sleep(time.Second); return nil },
			del: func(string) error { time.Sleep(time.Second); return errors.New("retry") },
		}
		batch := multiBatch(9)
		batch.fields[8].ExistingKey = "old/0"
		delete(batch.files, "8")
		saved, err := batch.Save(ctx, store, func(files map[string]Stored) error {
			if store.active != 0 || len(files) != 9 {
				t.Fatal("persist before puts completed")
			}
			for i := range 8 {
				name := strconv.Itoa(i)
				if !strings.HasPrefix(files[name].Key, name+"/") {
					t.Fatal(files)
				}
			}
			cancel()
			return nil
		})
		var cleanup *CleanupError
		if !errors.As(err, &cleanup) || !cleanup.Committed || saved["8"].Key != "old/0" || store.peakDelete != 4 || store.peakPut != 4 || len(store.deletes) != 7 {
			t.Fatalf("unexpected cleanup: %+v, %+v", err, store)
		}
		if !slices.Equal(cleanup.Keys, []string{"old/1", "old/2", "old/3", "old/4", "old/5", "old/6", "old/7"}) {
			t.Fatal(cleanup.Keys)
		}
	})
}

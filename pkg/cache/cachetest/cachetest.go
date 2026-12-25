// Package cachetest provides the shared conformance test suite for
// cache.Backend implementations and their optional extensions (Counter, Adder,
// Toucher, Batcher).
package cachetest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/cache"
)

// Run verifies every cache.Backend contract and any optional extensions
// implemented by the backend returned by newBackend.
//
// newBackend must return a fresh, isolated backend per call along with an
// advance function that moves the backend's clock forward by the given
// duration. If advance is nil, clock-dependent expiry checks are skipped.
func Run(t *testing.T, newBackend func(*testing.T) (cache.Backend, func(time.Duration))) {
	t.Helper()

	t.Run("Backend/MissAndRoundTrip", func(t *testing.T) {
		b, _ := newBackend(t)
		ctx := context.Background()

		if v, ok, err := b.Get(ctx, "missing"); v != nil || ok || err != nil {
			t.Fatalf("missing key: got (%q, %v, %v), want (nil, false, nil)", v, ok, err)
		}

		input := []byte("hello-world")
		if err := b.Set(ctx, "k", input, time.Minute); err != nil {
			t.Fatalf("Set: %v", err)
		}
		// Mutating caller input must not alter cached value.
		input[0] = 'X'

		got, ok, err := b.Get(ctx, "k")
		if err != nil || !ok || string(got) != "hello-world" {
			t.Fatalf("Get after Set: got (%q, %v, %v)", got, ok, err)
		}
		// Mutating returned slice must not alter cached value.
		got[0] = 'Y'

		got2, ok, err := b.Get(ctx, "k")
		if err != nil || !ok || string(got2) != "hello-world" {
			t.Fatalf("Get after mutating caller copy: got (%q, %v, %v)", got2, ok, err)
		}

		// Overwrite replaces value.
		if err := b.Set(ctx, "k", []byte("updated"), time.Minute); err != nil {
			t.Fatalf("Set overwrite: %v", err)
		}
		got3, ok, err := b.Get(ctx, "k")
		if err != nil || !ok || string(got3) != "updated" {
			t.Fatalf("Get after overwrite: got (%q, %v, %v)", got3, ok, err)
		}
	})

	t.Run("Backend/EmptyValue", func(t *testing.T) {
		b, _ := newBackend(t)
		ctx := context.Background()

		if err := b.Set(ctx, "nilval", nil, time.Minute); err != nil {
			t.Fatalf("Set nil: %v", err)
		}
		if v, ok, err := b.Get(ctx, "nilval"); err != nil || !ok || len(v) != 0 {
			t.Fatalf("Get nil value: got (%q, %v, %v), want empty hit", v, ok, err)
		}

		if err := b.Set(ctx, "emptyval", []byte{}, time.Minute); err != nil {
			t.Fatalf("Set empty slice: %v", err)
		}
		if v, ok, err := b.Get(ctx, "emptyval"); err != nil || !ok || len(v) != 0 {
			t.Fatalf("Get empty slice: got (%q, %v, %v), want empty hit", v, ok, err)
		}
	})

	t.Run("Backend/TTLBoundary", func(t *testing.T) {
		b, advance := newBackend(t)
		if advance == nil {
			t.Skip("backend does not expose controllable clock")
		}
		ctx := context.Background()

		if err := b.Set(ctx, "ttl", []byte("alive"), time.Second); err != nil {
			t.Fatalf("Set: %v", err)
		}
		advance(999 * time.Millisecond)
		if v, ok, err := b.Get(ctx, "ttl"); err != nil || !ok || string(v) != "alive" {
			t.Fatalf("before TTL boundary: got (%q, %v, %v)", v, ok, err)
		}
		advance(time.Millisecond)
		if v, ok, err := b.Get(ctx, "ttl"); err != nil || ok || v != nil {
			t.Fatalf("at TTL boundary: got (%q, %v, %v), want miss", v, ok, err)
		}
	})

	t.Run("Backend/Delete", func(t *testing.T) {
		b, _ := newBackend(t)
		ctx := context.Background()

		if err := b.Delete(ctx, "never-existed"); err != nil {
			t.Fatalf("Delete missing key must succeed: %v", err)
		}
		if err := b.Set(ctx, "k", []byte("v"), time.Minute); err != nil {
			t.Fatalf("Set: %v", err)
		}
		if err := b.Delete(ctx, "k"); err != nil {
			t.Fatalf("Delete existing key: %v", err)
		}
		if v, ok, err := b.Get(ctx, "k"); err != nil || ok || v != nil {
			t.Fatalf("Get after Delete: got (%q, %v, %v), want miss", v, ok, err)
		}
		if err := b.Delete(ctx, "k"); err != nil {
			t.Fatalf("second Delete must succeed: %v", err)
		}
	})

	t.Run("Backend/ValidationAndCancellation", func(t *testing.T) {
		b, _ := newBackend(t)
		ctx := context.Background()

		// Maximum valid key length (1024 bytes) must succeed.
		maxKey := strings.Repeat("a", 1024)
		if err := b.Set(ctx, maxKey, []byte("ok"), time.Minute); err != nil {
			t.Fatalf("Set 1024-byte key: %v", err)
		}
		if v, ok, err := b.Get(ctx, maxKey); err != nil || !ok || string(v) != "ok" {
			t.Fatalf("Get 1024-byte key: (%q, %v, %v)", v, ok, err)
		}
		if err := b.Delete(ctx, maxKey); err != nil {
			t.Fatalf("Delete 1024-byte key: %v", err)
		}

		for _, key := range []string{"", strings.Repeat("x", 1025)} {
			if _, _, err := b.Get(ctx, key); !errors.Is(err, cache.ErrInvalidKey) {
				t.Fatalf("Get(%d bytes): got %v, want ErrInvalidKey", len(key), err)
			}
			if err := b.Set(ctx, key, []byte("v"), time.Second); !errors.Is(err, cache.ErrInvalidKey) {
				t.Fatalf("Set(%d bytes): got %v, want ErrInvalidKey", len(key), err)
			}
			if err := b.Delete(ctx, key); !errors.Is(err, cache.ErrInvalidKey) {
				t.Fatalf("Delete(%d bytes): got %v, want ErrInvalidKey", len(key), err)
			}
		}

		for _, ttl := range []time.Duration{0, -time.Millisecond, -time.Second} {
			if err := b.Set(ctx, "k", []byte("v"), ttl); !errors.Is(err, cache.ErrInvalidTTL) {
				t.Fatalf("Set(ttl=%v): got %v, want ErrInvalidTTL", ttl, err)
			}
		}

		canceled, cancel := context.WithCancel(ctx)
		cancel()
		if _, _, err := b.Get(canceled, "k"); !errors.Is(err, context.Canceled) {
			t.Fatalf("Get canceled: %v", err)
		}
		if err := b.Set(canceled, "k", []byte("v"), time.Second); !errors.Is(err, context.Canceled) {
			t.Fatalf("Set canceled: %v", err)
		}
		if err := b.Delete(canceled, "k"); !errors.Is(err, context.Canceled) {
			t.Fatalf("Delete canceled: %v", err)
		}
	})

	t.Run("Backend/ConcurrentAccess", func(t *testing.T) {
		b, _ := newBackend(t)
		ctx := context.Background()
		var wg sync.WaitGroup
		for i := range 16 {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				key := fmt.Sprintf("k-%d", id%4)
				for j := range 25 {
					val := []byte(fmt.Sprintf("v-%d-%d", id, j))
					if err := b.Set(ctx, key, val, time.Minute); err != nil {
						t.Errorf("Set: %v", err)
					}
					if _, _, err := b.Get(ctx, key); err != nil {
						t.Errorf("Get: %v", err)
					}
					if j%5 == 0 {
						if err := b.Delete(ctx, key); err != nil {
							t.Errorf("Delete: %v", err)
						}
					}
				}
			}(i)
		}
		wg.Wait()
	})

	// Optional Counter conformance.
	probe, _ := newBackend(t)
	if _, ok := probe.(cache.Counter); ok {
		t.Run("Counter", func(t *testing.T) {
			runCounterTests(t, newBackend)
		})
	}
	if _, ok := probe.(cache.Adder); ok {
		t.Run("Adder", func(t *testing.T) {
			runAdderTests(t, newBackend)
		})
	}
	if _, ok := probe.(cache.Toucher); ok {
		t.Run("Toucher", func(t *testing.T) {
			runToucherTests(t, newBackend)
		})
	}
	if _, ok := probe.(cache.Batcher); ok {
		t.Run("Batcher", func(t *testing.T) {
			runBatcherTests(t, newBackend)
		})
	}
}

func runCounterTests(t *testing.T, newBackend func(*testing.T) (cache.Backend, func(time.Duration))) {
	t.Run("AtomicIncrementAndFirstExpiry", func(t *testing.T) {
		b, advance := newBackend(t)
		c := b.(cache.Counter)
		ctx := context.Background()

		var wg sync.WaitGroup
		for range 20 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for range 10 {
					if _, err := c.Increment(ctx, "hits", 1, time.Minute); err != nil {
						t.Errorf("Increment: %v", err)
					}
				}
			}()
		}
		wg.Wait()

		v, ok, err := b.Get(ctx, "hits")
		if err != nil || !ok || string(v) != "200" {
			t.Fatalf("Get counter: (%q, %v, %v), want 200", v, ok, err)
		}

		// A counter read must return an independent copy.
		v[0] = '9'
		if batch, ok := b.(cache.Batcher); ok {
			got, err := batch.GetMany(ctx, []string{"hits"})
			if err != nil || string(got["hits"]) != "200" {
				t.Fatalf("GetMany counter: %q, %v", got["hits"], err)
			}
			got["hits"][0] = '8'
		}

		// Negative delta decrements cleanly.
		if n, err := c.Increment(ctx, "hits", -5, time.Hour); err != nil || n != 195 {
			t.Fatalf("decrement: (%d, %v), want 195", n, err)
		}

		if advance != nil {
			advance(59 * time.Second)
			if n, err := c.Increment(ctx, "hits", 2, time.Hour); err != nil || n != 197 {
				t.Fatalf("Increment before expiry: (%d, %v), want 197", n, err)
			}
			advance(time.Second)
			if n, err := c.Increment(ctx, "hits", 1, time.Minute); err != nil || n != 1 {
				t.Fatalf("expired counter must restart: (%d, %v), want 1", n, err)
			}
		}
	})

	t.Run("NonIntegerAndValidation", func(t *testing.T) {
		b, _ := newBackend(t)
		c := b.(cache.Counter)
		ctx := context.Background()

		if err := b.Set(ctx, "text", []byte("not-a-number"), time.Minute); err != nil {
			t.Fatalf("Set: %v", err)
		}
		if _, err := c.Increment(ctx, "text", 1, time.Minute); err == nil {
			t.Fatal("Increment on non-integer value succeeded")
		}
		for _, key := range []string{"", strings.Repeat("x", 1025)} {
			if _, err := c.Increment(ctx, key, 1, time.Second); !errors.Is(err, cache.ErrInvalidKey) {
				t.Fatalf("Increment invalid key: %v", err)
			}
		}
		for _, ttl := range []time.Duration{0, -time.Second} {
			if _, err := c.Increment(ctx, "k", 1, ttl); !errors.Is(err, cache.ErrInvalidTTL) {
				t.Fatalf("Increment invalid TTL: %v", err)
			}
		}
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := c.Increment(canceled, "k", 1, time.Second); !errors.Is(err, context.Canceled) {
			t.Fatalf("Increment canceled: %v", err)
		}
	})
}

func runAdderTests(t *testing.T, newBackend func(*testing.T) (cache.Backend, func(time.Duration))) {
	t.Run("AtomicConcurrentAdd", func(t *testing.T) {
		b, advance := newBackend(t)
		a := b.(cache.Adder)
		ctx := context.Background()

		const workers = 32
		start := make(chan struct{})
		var winners atomic.Int32
		var winnerVal atomic.Value
		var wg sync.WaitGroup
		for i := range workers {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				<-start
				val := fmt.Sprintf("worker-%d", id)
				added, err := a.Add(ctx, "lock-key", []byte(val), time.Second)
				if err != nil {
					t.Errorf("Add: %v", err)
					return
				}
				if added {
					winners.Add(1)
					winnerVal.Store(val)
				}
			}(i)
		}
		close(start)
		wg.Wait()

		if got := winners.Load(); got != 1 {
			t.Fatalf("concurrent Add winners = %d, want exactly 1", got)
		}
		v, ok, err := b.Get(ctx, "lock-key")
		if err != nil || !ok || string(v) != winnerVal.Load().(string) {
			t.Fatalf("stored value (%q, %v, %v), want %q", v, ok, err, winnerVal.Load())
		}

		// Subsequent Add while unexpired returns false and preserves value.
		added, err := a.Add(ctx, "lock-key", []byte("other"), time.Second)
		if err != nil || added {
			t.Fatalf("Add on existing key: (%v, %v), want (false, nil)", added, err)
		}
		v2, ok, err := b.Get(ctx, "lock-key")
		if err != nil || !ok || string(v2) != string(v) {
			t.Fatalf("existing value overwritten: (%q, %v, %v)", v2, ok, err)
		}

		// After TTL expires, Add succeeds again.
		if advance != nil {
			advance(time.Second)
			added, err = a.Add(ctx, "lock-key", []byte("after-expiry"), time.Minute)
			if err != nil || !added {
				t.Fatalf("Add after expiry: (%v, %v), want (true, nil)", added, err)
			}
			v3, ok, err := b.Get(ctx, "lock-key")
			if err != nil || !ok || string(v3) != "after-expiry" {
				t.Fatalf("Get after expiry Add: (%q, %v, %v)", v3, ok, err)
			}
		}
	})

	t.Run("CopyEmptyAndValidation", func(t *testing.T) {
		b, _ := newBackend(t)
		a := b.(cache.Adder)
		ctx := context.Background()

		buf := []byte("owned")
		added, err := a.Add(ctx, "copy", buf, time.Minute)
		if err != nil || !added {
			t.Fatalf("Add: (%v, %v)", added, err)
		}
		buf[0] = 'X'
		if v, ok, err := b.Get(ctx, "copy"); err != nil || !ok || string(v) != "owned" {
			t.Fatalf("Add did not copy input: (%q, %v, %v)", v, ok, err)
		}

		// Empty value counts as present for subsequent Add.
		if added, err := a.Add(ctx, "empty", nil, time.Minute); err != nil || !added {
			t.Fatalf("Add empty: (%v, %v)", added, err)
		}
		if added, err := a.Add(ctx, "empty", []byte("x"), time.Minute); err != nil || added {
			t.Fatalf("second Add over empty: (%v, %v), want (false, nil)", added, err)
		}

		for _, key := range []string{"", strings.Repeat("x", 1025)} {
			if _, err := a.Add(ctx, key, []byte("v"), time.Second); !errors.Is(err, cache.ErrInvalidKey) {
				t.Fatalf("Add invalid key: %v", err)
			}
		}
		for _, ttl := range []time.Duration{0, -time.Second} {
			if _, err := a.Add(ctx, "k", []byte("v"), ttl); !errors.Is(err, cache.ErrInvalidTTL) {
				t.Fatalf("Add invalid TTL: %v", err)
			}
		}
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := a.Add(canceled, "k", []byte("v"), time.Second); !errors.Is(err, context.Canceled) {
			t.Fatalf("Add canceled: %v", err)
		}
	})
}

func runToucherTests(t *testing.T, newBackend func(*testing.T) (cache.Backend, func(time.Duration))) {
	t.Run("MissingExtendsAndExpired", func(t *testing.T) {
		b, advance := newBackend(t)
		tr := b.(cache.Toucher)
		ctx := context.Background()

		if touched, err := tr.Touch(ctx, "missing", time.Minute); err != nil || touched {
			t.Fatalf("Touch missing: (%v, %v), want (false, nil)", touched, err)
		}

		if err := b.Set(ctx, "k", []byte("payload"), time.Second); err != nil {
			t.Fatalf("Set: %v", err)
		}
		if advance != nil {
			advance(800 * time.Millisecond)
		}
		if touched, err := tr.Touch(ctx, "k", 2*time.Second); err != nil || !touched {
			t.Fatalf("Touch existing: (%v, %v), want (true, nil)", touched, err)
		}
		if advance != nil {
			// Original 1s TTL would have expired after another 200ms; new 2s TTL keeps it alive.
			advance(500 * time.Millisecond)
			if v, ok, err := b.Get(ctx, "k"); err != nil || !ok || string(v) != "payload" {
				t.Fatalf("Get after Touch: (%q, %v, %v)", v, ok, err)
			}
			// Advance past the refreshed 2s TTL.
			advance(1500 * time.Millisecond)
			if v, ok, err := b.Get(ctx, "k"); err != nil || ok || v != nil {
				t.Fatalf("Get after refreshed TTL: (%q, %v, %v), want miss", v, ok, err)
			}
			if touched, err := tr.Touch(ctx, "k", time.Minute); err != nil || touched {
				t.Fatalf("Touch expired: (%v, %v), want (false, nil)", touched, err)
			}
		}
	})

	t.Run("ValidationAndCancellation", func(t *testing.T) {
		b, _ := newBackend(t)
		tr := b.(cache.Toucher)
		ctx := context.Background()

		for _, key := range []string{"", strings.Repeat("x", 1025)} {
			if _, err := tr.Touch(ctx, key, time.Second); !errors.Is(err, cache.ErrInvalidKey) {
				t.Fatalf("Touch invalid key: %v", err)
			}
		}
		for _, ttl := range []time.Duration{0, -time.Second} {
			if _, err := tr.Touch(ctx, "k", ttl); !errors.Is(err, cache.ErrInvalidTTL) {
				t.Fatalf("Touch invalid TTL: %v", err)
			}
		}
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := tr.Touch(canceled, "k", time.Second); !errors.Is(err, context.Canceled) {
			t.Fatalf("Touch canceled: %v", err)
		}
	})
}

func runBatcherTests(t *testing.T, newBackend func(*testing.T) (cache.Backend, func(time.Duration))) {
	t.Run("SetGetDeleteAndIsolation", func(t *testing.T) {
		b, advance := newBackend(t)
		batch := b.(cache.Batcher)
		ctx := context.Background()

		aVal := []byte("alpha")
		bVal := []byte("beta")
		items := map[string][]byte{
			"a":     aVal,
			"b":     bVal,
			"empty": nil,
		}
		if err := batch.SetMany(ctx, items, time.Second); err != nil {
			t.Fatalf("SetMany: %v", err)
		}
		// Mutate input slices after SetMany.
		aVal[0] = 'X'
		bVal[0] = 'Y'

		got, err := batch.GetMany(ctx, []string{"a", "b", "empty", "missing"})
		if err != nil {
			t.Fatalf("GetMany: %v", err)
		}
		if len(got) != 3 {
			t.Fatalf("GetMany len = %d, want 3 (%v)", len(got), got)
		}
		if string(got["a"]) != "alpha" || string(got["b"]) != "beta" {
			t.Fatalf("GetMany values = %q, %q", got["a"], got["b"])
		}
		if v, ok := got["empty"]; !ok || len(v) != 0 {
			t.Fatalf("GetMany empty = (%q, %v), want empty hit", v, ok)
		}
		if _, ok := got["missing"]; ok {
			t.Fatal("GetMany returned missing key")
		}

		// Mutate returned slices and verify backend isolation.
		got["a"][0] = 'Z'
		got2, err := batch.GetMany(ctx, []string{"a"})
		if err != nil || string(got2["a"]) != "alpha" {
			t.Fatalf("GetMany returned shared slice: (%q, %v)", got2["a"], err)
		}

		// DeleteMany removes subset and ignores missing keys.
		if err := batch.DeleteMany(ctx, []string{"a", "missing"}); err != nil {
			t.Fatalf("DeleteMany: %v", err)
		}
		got3, err := batch.GetMany(ctx, []string{"a", "b", "empty"})
		if err != nil {
			t.Fatalf("GetMany after DeleteMany: %v", err)
		}
		if _, ok := got3["a"]; ok {
			t.Fatal("deleted key still present")
		}
		if string(got3["b"]) != "beta" {
			t.Fatalf("surviving key b = %q", got3["b"])
		}

		// Expiry applies to SetMany entries.
		if advance != nil {
			advance(time.Second)
			got4, err := batch.GetMany(ctx, []string{"b", "empty"})
			if err != nil || len(got4) != 0 {
				t.Fatalf("GetMany after expiry: (%v, %v), want empty", got4, err)
			}
		}
	})

	t.Run("EmptyInputsValidationAndCancellation", func(t *testing.T) {
		b, _ := newBackend(t)
		batch := b.(cache.Batcher)
		ctx := context.Background()

		if got, err := batch.GetMany(ctx, nil); err != nil || len(got) != 0 {
			t.Fatalf("GetMany(nil): (%v, %v)", got, err)
		}
		if got, err := batch.GetMany(ctx, []string{}); err != nil || len(got) != 0 {
			t.Fatalf("GetMany([]): (%v, %v)", got, err)
		}
		if err := batch.SetMany(ctx, nil, time.Second); err != nil {
			t.Fatalf("SetMany(nil): %v", err)
		}
		if err := batch.DeleteMany(ctx, nil); err != nil {
			t.Fatalf("DeleteMany(nil): %v", err)
		}

		// Invalid key rejects entire call without mutating valid keys.
		if err := b.Set(ctx, "keep", []byte("safe"), time.Minute); err != nil {
			t.Fatalf("Set: %v", err)
		}
		for _, bad := range []string{"", strings.Repeat("x", 1025)} {
			if _, err := batch.GetMany(ctx, []string{"keep", bad}); !errors.Is(err, cache.ErrInvalidKey) {
				t.Fatalf("GetMany invalid key: %v", err)
			}
			if err := batch.SetMany(ctx, map[string][]byte{"fresh": []byte("v"), bad: []byte("v")}, time.Minute); !errors.Is(err, cache.ErrInvalidKey) {
				t.Fatalf("SetMany invalid key: %v", err)
			}
			if _, ok, _ := b.Get(ctx, "fresh"); ok {
				t.Fatal("SetMany partially wrote before rejecting invalid key")
			}
			if err := batch.DeleteMany(ctx, []string{"keep", bad}); !errors.Is(err, cache.ErrInvalidKey) {
				t.Fatalf("DeleteMany invalid key: %v", err)
			}
			if v, ok, _ := b.Get(ctx, "keep"); !ok || string(v) != "safe" {
				t.Fatal("DeleteMany partially deleted before rejecting invalid key")
			}
		}

		for _, ttl := range []time.Duration{0, -time.Second} {
			if err := batch.SetMany(ctx, map[string][]byte{"k": []byte("v")}, ttl); !errors.Is(err, cache.ErrInvalidTTL) {
				t.Fatalf("SetMany invalid TTL: %v", err)
			}
			if err := batch.SetMany(ctx, nil, ttl); !errors.Is(err, cache.ErrInvalidTTL) {
				t.Fatalf("SetMany empty with invalid TTL: %v", err)
			}
		}

		canceled, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := batch.GetMany(canceled, []string{"keep"}); !errors.Is(err, context.Canceled) {
			t.Fatalf("GetMany canceled: %v", err)
		}
		if err := batch.SetMany(canceled, map[string][]byte{"k": []byte("v")}, time.Second); !errors.Is(err, context.Canceled) {
			t.Fatalf("SetMany canceled: %v", err)
		}
		if err := batch.DeleteMany(canceled, []string{"keep"}); !errors.Is(err, context.Canceled) {
			t.Fatalf("DeleteMany canceled: %v", err)
		}
	})

	t.Run("ConcurrentBatchAccess", func(t *testing.T) {
		b, _ := newBackend(t)
		batch := b.(cache.Batcher)
		ctx := context.Background()

		var wg sync.WaitGroup
		for i := range 12 {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				k1 := fmt.Sprintf("batch-%d-a", id%3)
				k2 := fmt.Sprintf("batch-%d-b", id%3)
				for j := range 20 {
					if err := batch.SetMany(ctx, map[string][]byte{
						k1: []byte(fmt.Sprintf("%d-%d", id, j)),
						k2: []byte("static"),
					}, time.Minute); err != nil {
						t.Errorf("SetMany: %v", err)
					}
					if _, err := batch.GetMany(ctx, []string{k1, k2}); err != nil {
						t.Errorf("GetMany: %v", err)
					}
					if j%5 == 0 {
						if err := batch.DeleteMany(ctx, []string{k1}); err != nil {
							t.Errorf("DeleteMany: %v", err)
						}
					}
				}
			}(i)
		}
		wg.Wait()
	})
}

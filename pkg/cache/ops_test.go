package cache

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestClientAddTouchAndBatch(t *testing.T) {
	b, err := NewMemoryBackend(100, 1024)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	now := time.Unix(2000, 0)
	b.memory.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	r, err := NewRegistry(map[string]Alias{
		"a": {Backend: b, Namespace: "app", Version: "1"},
		"b": {Backend: b, Namespace: "app", Version: "2"},
	})
	if err != nil {
		t.Fatal(err)
	}
	ca, _ := r.Lookup("a")
	cb, _ := r.Lookup("b")
	ctx := context.Background()

	// Add with byte-slice isolation and alias namespace separation.
	in := []byte("first")
	added, err := ca.Add(ctx, "k", in, time.Second)
	if err != nil || !added {
		t.Fatalf("ca.Add: (%v, %v)", added, err)
	}
	in[0] = 'X'

	// Second Add on same alias fails, but Add on other version succeeds.
	if added, err := ca.Add(ctx, "k", []byte("second"), time.Second); err != nil || added {
		t.Fatalf("ca.Add duplicate: (%v, %v)", added, err)
	}
	if added, err := cb.Add(ctx, "k", []byte("other-ver"), time.Second); err != nil || !added {
		t.Fatalf("cb.Add isolated version: (%v, %v)", added, err)
	}
	if v, ok, err := ca.Get(ctx, "k"); err != nil || !ok || string(v) != "first" {
		t.Fatalf("ca.Get: (%q, %v, %v)", v, ok, err)
	}

	// Touch extends ca's key without extending cb's key.
	advance(800 * time.Millisecond)
	if touched, err := ca.Touch(ctx, "k", 2*time.Second); err != nil || !touched {
		t.Fatalf("ca.Touch: (%v, %v)", touched, err)
	}
	advance(300 * time.Millisecond)
	if v, ok, err := ca.Get(ctx, "k"); err != nil || !ok || string(v) != "first" {
		t.Fatalf("ca.Get after Touch: (%q, %v, %v)", v, ok, err)
	}
	if _, ok, err := cb.Get(ctx, "k"); err != nil || ok {
		t.Fatalf("cb.Get should have expired: (%v, %v)", ok, err)
	}
	if touched, err := cb.Touch(ctx, "k", time.Minute); err != nil || touched {
		t.Fatalf("cb.Touch expired: (%v, %v)", touched, err)
	}

	// SetMany / GetMany / DeleteMany through Client.
	val1 := []byte("one")
	if err := ca.SetMany(ctx, map[string][]byte{"k1": val1, "k2": nil}, time.Minute); err != nil {
		t.Fatalf("SetMany: %v", err)
	}
	val1[0] = 'Z'

	got, err := ca.GetMany(ctx, []string{"k1", "k2", "k1", "missing"})
	if err != nil {
		t.Fatalf("GetMany: %v", err)
	}
	if len(got) != 2 || string(got["k1"]) != "one" {
		t.Fatalf("GetMany: %v", got)
	}
	if v, ok := got["k2"]; !ok || len(v) != 0 {
		t.Fatalf("GetMany empty: (%q, %v)", v, ok)
	}
	// Mutating returned slice must not affect cache.
	got["k1"][0] = 'Q'
	if v, ok, _ := ca.Get(ctx, "k1"); !ok || string(v) != "one" {
		t.Fatalf("GetMany returned shared slice: %q", v)
	}
	// Version isolation on GetMany.
	if gotB, err := cb.GetMany(ctx, []string{"k1", "k2"}); err != nil || len(gotB) != 0 {
		t.Fatalf("cb.GetMany leaked keys: (%v, %v)", gotB, err)
	}
	if err := ca.DeleteMany(ctx, []string{"k1", "k1", "missing"}); err != nil {
		t.Fatalf("DeleteMany: %v", err)
	}
	if got, err := ca.GetMany(ctx, []string{"k1", "k2"}); err != nil || len(got) != 1 {
		t.Fatalf("GetMany after DeleteMany: (%v, %v)", got, err)
	}
}

func TestClientOpsValidationAndUnsupported(t *testing.T) {
	b, _ := NewMemoryBackend(100, 1024)
	r, _ := NewRegistry(map[string]Alias{
		"plain": {Backend: plainBackend{b}, Namespace: "app", Version: "1"},
	})
	plain, _ := r.Lookup("plain")
	ctx := context.Background()

	// Unsupported Add/Touch return sentinel errors.
	if _, err := plain.Add(ctx, "k", []byte("v"), time.Minute); !errors.Is(err, ErrAddUnsupported) {
		t.Fatalf("plain.Add: got %v, want ErrAddUnsupported", err)
	}
	if _, err := plain.Touch(ctx, "k", time.Minute); !errors.Is(err, ErrTouchUnsupported) {
		t.Fatalf("plain.Touch: got %v, want ErrTouchUnsupported", err)
	}

	// Sequential fallback for Batcher on plainBackend.
	in := []byte("fallback")
	if err := plain.SetMany(ctx, map[string][]byte{"a": in, "empty": nil}, time.Minute); err != nil {
		t.Fatalf("plain.SetMany fallback: %v", err)
	}
	in[0] = 'X'

	got, err := plain.GetMany(ctx, []string{"a", "empty", "missing", "a"})
	if err != nil {
		t.Fatalf("plain.GetMany fallback: %v", err)
	}
	if len(got) != 2 || string(got["a"]) != "fallback" {
		t.Fatalf("plain.GetMany fallback result: %v", got)
	}
	if v, ok := got["empty"]; !ok || len(v) != 0 {
		t.Fatalf("plain.GetMany empty: (%q, %v)", v, ok)
	}
	got["a"][0] = 'Y'
	if v, ok, _ := plain.Get(ctx, "a"); !ok || string(v) != "fallback" {
		t.Fatalf("plain.GetMany shared slice: %q", v)
	}

	if err := plain.DeleteMany(ctx, []string{"a", "missing", "a"}); err != nil {
		t.Fatalf("plain.DeleteMany fallback: %v", err)
	}
	if got, err := plain.GetMany(ctx, []string{"a", "empty"}); err != nil || len(got) != 1 {
		t.Fatalf("plain.GetMany after DeleteMany: (%v, %v)", got, err)
	}

	// Empty inputs succeed cleanly.
	if got, err := plain.GetMany(ctx, nil); err != nil || len(got) != 0 {
		t.Fatalf("GetMany(nil): (%v, %v)", got, err)
	}
	if err := plain.SetMany(ctx, nil, time.Minute); err != nil {
		t.Fatalf("SetMany(nil): %v", err)
	}
	if err := plain.DeleteMany(ctx, nil); err != nil {
		t.Fatalf("DeleteMany(nil): %v", err)
	}

	// Validation: invalid keys, invalid TTLs, canceled context.
	for _, bad := range []string{"", strings.Repeat("x", 1025)} {
		if _, err := plain.Add(ctx, bad, []byte("v"), time.Second); !errors.Is(err, ErrInvalidKey) {
			t.Fatalf("Add invalid key: %v", err)
		}
		if _, err := plain.Touch(ctx, bad, time.Second); !errors.Is(err, ErrInvalidKey) {
			t.Fatalf("Touch invalid key: %v", err)
		}
		if _, err := plain.GetMany(ctx, []string{"ok", bad}); !errors.Is(err, ErrInvalidKey) {
			t.Fatalf("GetMany invalid key: %v", err)
		}
		if err := plain.SetMany(ctx, map[string][]byte{"ok": []byte("v"), bad: []byte("v")}, time.Second); !errors.Is(err, ErrInvalidKey) {
			t.Fatalf("SetMany invalid key: %v", err)
		}
		if err := plain.DeleteMany(ctx, []string{"ok", bad}); !errors.Is(err, ErrInvalidKey) {
			t.Fatalf("DeleteMany invalid key: %v", err)
		}
	}
	for _, ttl := range []time.Duration{0, -time.Second} {
		if _, err := plain.Add(ctx, "k", []byte("v"), ttl); !errors.Is(err, ErrInvalidTTL) {
			t.Fatalf("Add invalid TTL: %v", err)
		}
		if _, err := plain.Touch(ctx, "k", ttl); !errors.Is(err, ErrInvalidTTL) {
			t.Fatalf("Touch invalid TTL: %v", err)
		}
		if err := plain.SetMany(ctx, nil, ttl); !errors.Is(err, ErrInvalidTTL) {
			t.Fatalf("SetMany invalid TTL: %v", err)
		}
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := plain.Add(canceled, "k", []byte("v"), time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("Add canceled: %v", err)
	}
	if _, err := plain.Touch(canceled, "k", time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("Touch canceled: %v", err)
	}
	if _, err := plain.GetMany(canceled, []string{"k"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("GetMany canceled: %v", err)
	}
	if err := plain.SetMany(canceled, map[string][]byte{"k": []byte("v")}, time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("SetMany canceled: %v", err)
	}
	if err := plain.DeleteMany(canceled, []string{"k"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("DeleteMany canceled: %v", err)
	}
}

type brokenOpsBackend struct {
	brokenBackend
}

func (b brokenOpsBackend) Add(context.Context, string, []byte, time.Duration) (bool, error) {
	return true, b.err
}
func (b brokenOpsBackend) Touch(context.Context, string, time.Duration) (bool, error) {
	return true, b.err
}
func (b brokenOpsBackend) GetMany(context.Context, []string) (map[string][]byte, error) {
	return map[string][]byte{"x": []byte("bad")}, b.err
}
func (b brokenOpsBackend) SetMany(context.Context, map[string][]byte, time.Duration) error {
	return b.err
}
func (b brokenOpsBackend) DeleteMany(context.Context, []string) error { return b.err }

func TestClientOpsErrorPropagation(t *testing.T) {
	failure := errors.New("backend down")
	r, _ := NewRegistry(map[string]Alias{
		"ops":   {Backend: brokenOpsBackend{brokenBackend{failure}}, Namespace: "app", Version: "1"},
		"plain": {Backend: brokenBackend{failure}, Namespace: "app", Version: "1"},
	})
	ops, _ := r.Lookup("ops")
	plain, _ := r.Lookup("plain")
	ctx := context.Background()

	if added, err := ops.Add(ctx, "k", []byte("v"), time.Second); added || !errors.Is(err, failure) {
		t.Fatalf("ops.Add: (%v, %v)", added, err)
	}
	if touched, err := ops.Touch(ctx, "k", time.Second); touched || !errors.Is(err, failure) {
		t.Fatalf("ops.Touch: (%v, %v)", touched, err)
	}
	if got, err := ops.GetMany(ctx, []string{"k"}); got != nil || !errors.Is(err, failure) {
		t.Fatalf("ops.GetMany: (%v, %v)", got, err)
	}
	if err := ops.SetMany(ctx, map[string][]byte{"k": []byte("v")}, time.Second); !errors.Is(err, failure) {
		t.Fatalf("ops.SetMany: %v", err)
	}
	if err := ops.DeleteMany(ctx, []string{"k"}); !errors.Is(err, failure) {
		t.Fatalf("ops.DeleteMany: %v", err)
	}

	// Sequential fallback error propagation.
	if got, err := plain.GetMany(ctx, []string{"k"}); got != nil || !errors.Is(err, failure) {
		t.Fatalf("plain.GetMany: (%v, %v)", got, err)
	}
	if err := plain.SetMany(ctx, map[string][]byte{"k": []byte("v")}, time.Second); !errors.Is(err, failure) {
		t.Fatalf("plain.SetMany: %v", err)
	}
	if err := plain.DeleteMany(ctx, []string{"k"}); !errors.Is(err, failure) {
		t.Fatalf("plain.DeleteMany: %v", err)
	}
}

func TestMemoryOversizeLimits(t *testing.T) {
	m, err := NewMemory(2, 3)
	if err != nil {
		t.Fatal(err)
	}
	if added, err := m.Add("k", []byte("1234"), time.Second); added || err == nil {
		t.Fatalf("oversize Add accepted: (%v, %v)", added, err)
	}
	if err := m.SetMany(map[string][]byte{"ok": []byte("123"), "big": []byte("1234")}, time.Second); err == nil {
		t.Fatal("oversize SetMany accepted")
	}
	if _, ok := m.Get("ok"); ok {
		t.Fatal("SetMany partially mutated before oversize rejection")
	}
}

func TestClientConcurrentAdd(t *testing.T) {
	b, _ := NewMemoryBackend(100, 1024)
	r, _ := NewRegistry(map[string]Alias{"default": {Backend: b, Namespace: "app", Version: "1"}})
	c, _ := r.Lookup("default")
	ctx := context.Background()

	start := make(chan struct{})
	var winners atomic.Int32
	var wg sync.WaitGroup
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			ok, err := c.Add(ctx, "once", []byte("winner"), time.Minute)
			if err != nil {
				t.Errorf("Add: %v", err)
				return
			}
			if ok {
				winners.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	if got := winners.Load(); got != 1 {
		t.Fatalf("winners = %d, want 1", got)
	}
}

type borrowedBatchBackend struct {
	*MemoryBackend
	value []byte
}

func (b *borrowedBatchBackend) GetMany(_ context.Context, keys []string) (map[string][]byte, error) {
	return map[string][]byte{keys[0]: b.value}, nil
}

func TestClientGetManyCopiesOverriddenBatchResults(t *testing.T) {
	b := &borrowedBatchBackend{value: []byte("value")}
	c := &Client{backend: b}
	got, err := c.GetMany(t.Context(), []string{"key"})
	if err != nil {
		t.Fatal(err)
	}
	b.value[0] = 'X'
	if string(got["key"]) != "value" {
		t.Fatalf("backend mutation leaked into result: %q", got["key"])
	}
	got["key"][1] = 'Y'
	if string(b.value) != "Xalue" {
		t.Fatalf("caller mutation leaked into backend: %q", b.value)
	}
}

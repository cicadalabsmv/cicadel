package cache

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestAliasIsolationAndInvalidation(t *testing.T) {
	b, _ := NewMemoryBackend(100, 100)
	makeClient := func(name, ns, version string) *Client {
		r, err := NewRegistry(map[string]Alias{name: {Backend: b, Namespace: ns, Version: version}})
		if err != nil {
			t.Fatal(err)
		}
		c, err := r.Lookup(name)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	ctx := context.Background()
	a := makeClient("default", "app", "1")
	input := []byte("private")
	if err := a.Set(ctx, "key", input, time.Minute); err != nil {
		t.Fatal(err)
	}
	input[0] = 'X'
	for _, c := range []*Client{makeClient("other", "app", "1"), makeClient("default", "other", "1"), makeClient("default", "app", "2")} {
		if _, ok, err := c.Get(ctx, "key"); ok || err != nil {
			t.Fatalf("namespace leak: %v %v", ok, err)
		}
	}
	v, ok, err := a.Get(ctx, "key")
	if string(v) != "private" || !ok || err != nil {
		t.Fatalf("get %q %v %v", v, ok, err)
	}
	v[0] = 'X'
	v, _, _ = a.Get(ctx, "key")
	if string(v) != "private" {
		t.Fatal("mutable output")
	}
	if err := a.Delete(ctx, "key"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := a.Get(ctx, "key"); ok {
		t.Fatal("delete failed")
	}
}
func TestBackendExpiryCancellationAndLimits(t *testing.T) {
	b, _ := NewMemoryBackend(1, 3)
	ctx := context.Background()
	now := time.Now()
	b.memory.now = func() time.Time { return now }
	if err := b.Set(ctx, "a", []byte("123"), time.Second); err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := b.Delete(canceled, "a"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := b.Set(canceled, "a", nil, time.Second); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, _, err := b.Get(canceled, "a"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := b.Set(ctx, "a", []byte("1234"), time.Second); err == nil {
		t.Fatal("oversize accepted")
	}
	if v, ok, _ := b.Get(ctx, "a"); !ok || string(v) != "123" {
		t.Fatal("failed write altered value")
	}
	now = now.Add(time.Second)
	if _, ok, _ := b.Get(ctx, "a"); ok {
		t.Fatal("expiry boundary")
	}
	for _, key := range []string{"", strings.Repeat("x", 1025)} {
		if _, _, err := b.Get(ctx, key); !errors.Is(err, ErrInvalidKey) {
			t.Fatal(err)
		}
	}
	if err := b.Set(ctx, "a", nil, 0); !errors.Is(err, ErrInvalidTTL) {
		t.Fatal(err)
	}
}

type brokenBackend struct{ err error }

func (b brokenBackend) Get(context.Context, string) ([]byte, bool, error) {
	return []byte("unsafe"), true, b.err
}
func (b brokenBackend) Set(context.Context, string, []byte, time.Duration) error { return b.err }
func (b brokenBackend) Delete(context.Context, string) error                     { return b.err }
func TestBackendErrorsAndConcurrentClients(t *testing.T) {
	ctx := context.Background()
	failure := errors.New("unavailable")
	r, _ := NewRegistry(map[string]Alias{"default": {brokenBackend{failure}, "app", "1"}})
	c, _ := r.Lookup("default")
	if v, ok, err := c.Get(ctx, "a"); v != nil || ok || !errors.Is(err, failure) {
		t.Fatalf("%q %v %v", v, ok, err)
	}
	if err := c.Set(ctx, "a", nil, time.Second); !errors.Is(err, failure) {
		t.Fatal(err)
	}
	if err := c.Delete(ctx, "a"); !errors.Is(err, failure) {
		t.Fatal(err)
	}
	if _, err := r.Lookup("missing"); err == nil {
		t.Fatal("missing alias accepted")
	}
	b, _ := NewMemoryBackend(10, 10)
	aliases := map[string]Alias{"default": {b, "app", "1"}}
	r, _ = NewRegistry(aliases)
	delete(aliases, "default")
	c, _ = r.Lookup("default")
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				if err := c.Set(ctx, "key", []byte("value"), time.Minute); err != nil {
					t.Error(err)
				}
				c.Get(ctx, "key")
				c.Delete(ctx, "key")
			}
		}()
	}
	wg.Wait()
}

func TestRegistryValidationAndFraming(t *testing.T) {
	b, _ := NewMemoryBackend(10, 10)
	for _, a := range []Alias{{}, {Backend: b}, {Backend: b, Namespace: "app"}, {Backend: b, Version: "1"}} {
		if _, err := NewRegistry(map[string]Alias{"default": a}); err == nil {
			t.Fatal("incomplete alias accepted")
		}
	}
	if _, err := NewRegistry(map[string]Alias{"": {b, "app", "1"}}); err == nil {
		t.Fatal("empty alias accepted")
	}
	r1, _ := NewRegistry(map[string]Alias{"c": {b, "a", "bc"}})
	r2, _ := NewRegistry(map[string]Alias{"c": {b, "ab", "c"}})
	a, _ := r1.Lookup("c")
	other, _ := r2.Lookup("c")
	ctx := context.Background()
	if err := a.Set(ctx, "key", nil, time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := a.Get(ctx, "key"); !ok || err != nil {
		t.Fatal("empty value treated as miss")
	}
	if _, ok, err := other.Get(ctx, "key"); ok || err != nil {
		t.Fatal("ambiguous namespace framing")
	}
	for _, key := range []string{"", strings.Repeat("x", 1025)} {
		if err := a.Set(ctx, key, nil, time.Second); !errors.Is(err, ErrInvalidKey) {
			t.Fatal(err)
		}
		if _, _, err := a.Get(ctx, key); !errors.Is(err, ErrInvalidKey) {
			t.Fatal(err)
		}
		if err := a.Delete(ctx, key); !errors.Is(err, ErrInvalidKey) {
			t.Fatal(err)
		}
	}
}

type plainBackend struct{ Backend }

func TestClientIncrement(t *testing.T) {
	b, _ := NewMemoryBackend(100, 100)
	now := time.Unix(1000, 0)
	b.memory.now = func() time.Time { return now }
	r, _ := NewRegistry(map[string]Alias{"limits": {Backend: b, Namespace: "app", Version: "1"}})
	c, _ := r.Lookup("limits")
	ctx := context.Background()
	var wg sync.WaitGroup
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := c.Increment(ctx, "hits", 1, time.Minute); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if v, ok, err := c.Get(ctx, "hits"); string(v) != "50" || !ok || err != nil {
		t.Fatalf("get %q %v %v", v, ok, err)
	}
	// An existing counter keeps its first expiry rather than extending it.
	now = now.Add(59 * time.Second)
	if n, err := c.Increment(ctx, "hits", 2, time.Hour); n != 52 || err != nil {
		t.Fatal(n, err)
	}
	now = now.Add(time.Second)
	if n, err := c.Increment(ctx, "hits", 1, time.Minute); n != 1 || err != nil {
		t.Fatal("expired counter must restart", n, err)
	}
	_ = c.Set(ctx, "text", []byte("abc"), time.Minute)
	if _, err := c.Increment(ctx, "text", 1, time.Minute); err == nil {
		t.Fatal("non-integer value incremented")
	}
	if _, err := c.Increment(ctx, "hits", 1, 0); !errors.Is(err, ErrInvalidTTL) {
		t.Fatal(err)
	}
	r, _ = NewRegistry(map[string]Alias{"plain": {Backend: plainBackend{b}, Namespace: "app", Version: "1"}})
	plain, _ := r.Lookup("plain")
	if _, err := plain.Increment(ctx, "hits", 1, time.Minute); !errors.Is(err, ErrCounterUnsupported) {
		t.Fatal(err)
	}
}

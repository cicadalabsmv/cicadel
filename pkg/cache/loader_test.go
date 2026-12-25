package cache

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func testLoader(t *testing.T) *Loader {
	t.Helper()
	b, _ := NewMemoryBackend(10, 100)
	r, _ := NewRegistry(map[string]Alias{"a": {b, "test", "1"}})
	c, _ := r.Lookup("a")
	l, err := NewLoader(c)
	if err != nil {
		t.Fatal(err)
	}
	return l
}
func TestLoaderSharedCancellationAndOwnership(t *testing.T) {
	l := testLoader(t)
	started, release := make(chan struct{}), make(chan struct{})
	var count atomic.Int32
	load := func(ctx context.Context) ([]byte, error) {
		count.Add(1)
		close(started)
		select {
		case <-release:
			return []byte("value"), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	first := make(chan error, 1)
	go func() { _, err := l.Get(ctx, "k", time.Minute, load); first <- err }()
	<-started
	second := make(chan []byte, 1)
	go func() {
		v, err := l.Get(context.Background(), "k", time.Minute, load)
		if err != nil {
			t.Error(err)
		}
		second <- v
	}()
	deadline := time.After(time.Second)
	for {
		l.mu.Lock()
		n := l.calls["k"].waiters
		l.mu.Unlock()
		if n == 2 {
			break
		}
		select {
		case <-deadline:
			t.Fatal("second caller did not join")
		default:
			time.Sleep(time.Millisecond)
		}
	}
	cancel()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	close(release)
	v := <-second
	if string(v) != "value" || count.Load() != 1 {
		t.Fatalf("value %q calls %d", v, count.Load())
	}
	v[0] = 'X'
	got, err := l.Get(context.Background(), "k", time.Minute, load)
	if err != nil || string(got) != "value" {
		t.Fatalf("%q %v", got, err)
	}
}
func TestLoaderRetryAndAbandonment(t *testing.T) {
	l := testLoader(t)
	failure := errors.New("load failure")
	if _, err := l.Get(context.Background(), "k", time.Minute, func(context.Context) ([]byte, error) { return nil, failure }); !errors.Is(err, failure) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	started, stopped := make(chan struct{}), make(chan struct{})
	result := make(chan error, 1)
	go func() {
		_, err := l.Get(ctx, "k", time.Minute, func(ctx context.Context) ([]byte, error) {
			close(started)
			<-ctx.Done()
			close(stopped)
			return nil, ctx.Err()
		})
		result <- err
	}()
	<-started
	cancel()
	<-result
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("abandoned load not canceled")
	}
	v, err := l.Get(context.Background(), "k", time.Minute, func(context.Context) ([]byte, error) { return []byte("retry"), nil })
	if err != nil || string(v) != "retry" {
		t.Fatalf("%q %v", v, err)
	}
}

func TestLoaderIndependentKeysAndCacheFailure(t *testing.T) {
	l := testLoader(t)
	started, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := l.Get(context.Background(), "slow", time.Minute, func(context.Context) ([]byte, error) { close(started); <-release; return nil, nil })
		done <- err
	}()
	<-started
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	v, err := l.Get(ctx, "fast", time.Minute, func(context.Context) ([]byte, error) { return []byte("fast"), nil })
	close(release)
	if loadErr := <-done; loadErr != nil {
		t.Fatal(loadErr)
	}
	if err != nil || string(v) != "fast" {
		t.Fatalf("independent key blocked: %q %v", v, err)
	}
	failure := errors.New("backend unavailable")
	r, _ := NewRegistry(map[string]Alias{"a": {brokenBackend{failure}, "test", "1"}})
	c, _ := r.Lookup("a")
	broken, _ := NewLoader(c)
	_, err = broken.Get(context.Background(), "k", time.Minute, func(context.Context) ([]byte, error) { t.Error("load invoked after backend failure"); return nil, nil })
	if !errors.Is(err, failure) {
		t.Fatal(err)
	}
}

func TestBoundedLoaderAdmissionAndAbandonedExecution(t *testing.T) {
	base := testLoader(t)
	l, err := NewBoundedLoader(base.client, 1, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	started, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		_, err := l.Get(ctx, "slow", time.Minute, func(context.Context) ([]byte, error) {
			close(started)
			<-release
			return []byte("stale"), nil
		})
		done <- err
	}()
	<-started
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	_, err = l.Get(context.Background(), "replacement", time.Minute, func(context.Context) ([]byte, error) { t.Error("overload executed"); return nil, nil })
	if !errors.Is(err, ErrLoaderBusy) {
		t.Fatal(err)
	}
	close(release)
	deadline := time.Now().Add(time.Second)
	for {
		l.mu.Lock()
		active := l.active
		l.mu.Unlock()
		if active == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("slot not released")
		}
		time.Sleep(time.Millisecond)
	}
	v, err := l.Get(context.Background(), "replacement", time.Minute, func(context.Context) ([]byte, error) { return []byte("fresh"), nil })
	if err != nil || string(v) != "fresh" {
		t.Fatalf("%q %v", v, err)
	}
	if _, ok, err := base.client.Get(context.Background(), "slow"); ok || err != nil {
		t.Fatalf("abandoned write: %v %v", ok, err)
	}
}

func TestBoundedLoaderDeadline(t *testing.T) {
	base := testLoader(t)
	l, err := NewBoundedLoader(base.client, 1, 10*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	_, err = l.Get(context.Background(), "deadline", time.Minute, func(ctx context.Context) ([]byte, error) { <-ctx.Done(); return nil, ctx.Err() })
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	for _, limits := range []struct {
		n int
		d time.Duration
	}{{0, time.Second}, {1, 0}, {-1, time.Second}} {
		if _, err := NewBoundedLoader(base.client, limits.n, limits.d); err == nil {
			t.Fatal("invalid limits accepted")
		}
	}
}

// missBackend simulates one network round trip per operation without retaining writes.
type missBackend struct {
	Backend
	gets atomic.Int64
}

func (m *missBackend) Get(context.Context, string) ([]byte, bool, error) {
	m.gets.Add(1)
	time.Sleep(time.Millisecond)
	return nil, false, nil
}

func (*missBackend) Set(context.Context, string, []byte, time.Duration) error {
	time.Sleep(time.Millisecond)
	return nil
}

func BenchmarkLoaderMiss1msRTT(b *testing.B) {
	backend := &missBackend{}
	l, err := NewBoundedLoader(&Client{backend: backend}, 1, time.Second)
	if err != nil {
		b.Fatal(err)
	}
	load := func(context.Context) ([]byte, error) { return []byte("value"), nil }
	for b.Loop() {
		if _, err := l.Get(b.Context(), "key", time.Minute, load); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(backend.gets.Load())/float64(b.N), "GETs/op")
}

type observedBackend struct {
	Backend
	gets        atomic.Int32
	onFirstRead func()
}

func (b *observedBackend) Get(ctx context.Context, key string) ([]byte, bool, error) {
	v, ok, err := b.Backend.Get(ctx, key)
	if b.gets.Add(1) == 1 && b.onFirstRead != nil {
		b.onFirstRead()
	}
	return v, ok, err
}

func TestLoaderUncontendedMiss(t *testing.T) {
	l := testLoader(t)
	b := &observedBackend{Backend: l.client.backend}
	l.client.backend = b
	got, err := l.Get(t.Context(), "key", time.Minute, func(context.Context) ([]byte, error) {
		return []byte("filled"), nil
	})
	if err != nil || string(got) != "filled" || b.gets.Load() != 1 {
		t.Fatalf("got %q, %v with %d GETs, want filled with one GET", got, err, b.gets.Load())
	}
}

func TestLoaderRechecksMissAfterConcurrentFill(t *testing.T) {
	l := testLoader(t)
	var loads atomic.Int32
	load := func(context.Context) ([]byte, error) {
		loads.Add(1)
		return []byte("filled"), nil
	}
	b := &observedBackend{Backend: l.client.backend}
	l.client.backend = b
	// Finish a second caller's flight while the first read still holds a stale miss.
	b.onFirstRead = func() {
		got, err := l.Get(t.Context(), "key", time.Minute, load)
		if err != nil || string(got) != "filled" {
			t.Fatalf("concurrent fill: %q, %v", got, err)
		}
	}
	got, err := l.Get(t.Context(), "key", time.Minute, load)
	if err != nil || string(got) != "filled" {
		t.Fatalf("stale miss: %q, %v", got, err)
	}
	if b.gets.Load() != 3 || loads.Load() != 1 {
		t.Fatalf("got %d GETs and %d loads, want two reads, one recheck and one load", b.gets.Load(), loads.Load())
	}
}

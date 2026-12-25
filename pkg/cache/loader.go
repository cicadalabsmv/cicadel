package cache

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

// Loader coalesces concurrent misses within this process. Construct one per
// client and representation, then reuse it. It does not provide distributed locks.
// Load functions must honor context cancellation and must not recursively call
// this Loader for the same key. Cache failures are returned, never hidden.
type Loader struct {
	client       *Client
	completedGen atomic.Uint64
	mu           sync.Mutex
	calls        map[string]*loadCall
	limit        int
	active       int
	timeout      time.Duration
}
type loadCall struct {
	done    chan struct{}
	cancel  context.CancelFunc
	waiters int
	value   []byte
	err     error
}

func NewLoader(client *Client) (*Loader, error) {
	if client == nil {
		return nil, fmt.Errorf("cache loader requires a client")
	}
	return &Loader{client: client, calls: make(map[string]*loadCall)}, nil
}

// ErrLoaderBusy means every execution slot is occupied. Callers may retry or
// use their authoritative source according to application policy.
var ErrLoaderBusy = errors.New("cache loader capacity exhausted")

// NewBoundedLoader limits distinct executing loads and their context lifetime.
// Existing waiters for a key share its slot. A canceled function retains its slot
// until it returns, so functions that ignore cancellation cannot create unbounded
// replacement goroutines. The timeout includes the backend recheck and write.
func NewBoundedLoader(client *Client, maxConcurrent int, timeout time.Duration) (*Loader, error) {
	if maxConcurrent <= 0 || timeout <= 0 {
		return nil, fmt.Errorf("cache loader limits must be positive")
	}
	l, err := NewLoader(client)
	if err != nil {
		return nil, err
	}
	l.limit, l.timeout = maxConcurrent, timeout
	return l, nil
}

// Get returns a cached value or shares the first caller's load function and TTL
// with overlapping callers. The load context retains that caller's values but
// is canceled only when every waiter leaves. Each caller retains its own deadline.
// A canceled load may still write if its function ignores cancellation; this is
// best-effort cache population, not a transactional consistency boundary.
func (l *Loader) Get(ctx context.Context, key string, ttl time.Duration, load func(context.Context) ([]byte, error)) ([]byte, error) {
	if ttl <= 0 {
		return nil, ErrInvalidTTL
	}
	if load == nil {
		return nil, fmt.Errorf("cache loader requires a load function")
	}
	// Snapshot before the read without taking the coordination lock on hits.
	gen := l.completedGen.Load()
	value, ok, err := l.client.Get(ctx, key)
	if err != nil || ok {
		return value, err
	}
	l.mu.Lock()
	if err := ctx.Err(); err != nil {
		l.mu.Unlock()
		return nil, err
	}
	call := l.calls[key]
	if call == nil {
		if l.limit > 0 && l.active >= l.limit {
			l.mu.Unlock()
			return nil, ErrLoaderBusy
		}
		work := context.WithoutCancel(ctx)
		var cancel context.CancelFunc
		if l.timeout > 0 {
			work, cancel = context.WithTimeout(work, l.timeout)
		} else {
			work, cancel = context.WithCancel(work)
		}
		l.active++
		call = &loadCall{done: make(chan struct{}), cancel: cancel}
		l.calls[key] = call
		// A completed flight may have filled this key since the initial miss.
		// A global generation avoids retaining per-key history.
		recheck := gen != l.completedGen.Load()
		go l.run(work, key, ttl, load, call, recheck)
	}
	call.waiters++
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		call.waiters--
		if call.waiters == 0 {
			call.cancel()
			if l.calls[key] == call {
				// A write may already be visible when the last waiter cancels.
				l.completedGen.Add(1)
				delete(l.calls, key)
			}
		}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-call.done:
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return append([]byte(nil), call.value...), call.err
	}
}

func (l *Loader) run(ctx context.Context, key string, ttl time.Duration, load func(context.Context) ([]byte, error), call *loadCall, recheck bool) {
	defer call.cancel()
	var value []byte
	var ok bool
	err := ctx.Err()
	if recheck {
		value, ok, err = l.client.Get(ctx, key)
	}
	if err == nil && !ok {
		value, err = load(ctx)
		if err == nil {
			err = l.client.Set(ctx, key, value, ttl)
		}
	}
	if err == nil {
		call.value = append([]byte(nil), value...)
	}
	call.err = err
	l.mu.Lock()
	l.active--
	l.completedGen.Add(1)
	if l.calls[key] == call {
		delete(l.calls, key)
	}
	close(call.done)
	l.mu.Unlock()
}

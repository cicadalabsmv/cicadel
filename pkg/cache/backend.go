package cache

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/cache/internal/ownership"
)

// Backend distinguishes misses from operational failures. Implementations must
// support concurrent calls, copy byte slices at their boundary, honor positive
// TTLs, and make Delete of a missing key succeed. No durability is promised.
// Cancellation may race with a completed write; callers must not infer rollback.
type Backend interface {
	Get(context.Context, string) ([]byte, bool, error)
	Set(context.Context, string, []byte, time.Duration) error
	Delete(context.Context, string) error
}

// Counter is an optional Backend extension for atomic counters, used by rate
// limiting. Increment adds delta to the decimal integer stored at key and
// returns the result in one atomic step. A missing or expired key starts from
// zero and expires after ttl; an existing key keeps its expiry. Values written
// by Increment are readable with Get as decimal ASCII.
type Counter interface {
	Increment(ctx context.Context, key string, delta int64, ttl time.Duration) (int64, error)
}

// ErrCounterUnsupported is returned by Client.Increment when the alias backend
// does not implement Counter.
var ErrCounterUnsupported = errors.New("cache backend does not support atomic counters")

var ErrInvalidKey = errors.New("cache key must contain 1 to 1024 bytes")
var ErrInvalidTTL = errors.New("cache TTL must be positive")

// MemoryBackend adapts the bounded local cache without changing the legacy Store API.
// Expiry and eviction are process-local; it is unsuitable for shared coordination.
type MemoryBackend struct{ memory *Memory }

func init() { ownership.RegisterBatch[*MemoryBackend]() }

func NewMemoryBackend(capacity, maxValueBytes int) (*MemoryBackend, error) {
	m, err := NewMemory(capacity, maxValueBytes)
	if err != nil {
		return nil, err
	}
	return &MemoryBackend{memory: m}, nil
}
func validKey(key string) error {
	if len(key) == 0 || len(key) > 1024 {
		return ErrInvalidKey
	}
	return nil
}
func (m *MemoryBackend) Get(ctx context.Context, key string) ([]byte, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if err := validKey(key); err != nil {
		return nil, false, err
	}
	v, ok := m.memory.Get(key)
	return v, ok, nil
}
func (m *MemoryBackend) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validKey(key); err != nil {
		return err
	}
	if ttl <= 0 {
		return ErrInvalidTTL
	}
	return m.memory.Set(key, value, ttl)
}
func (m *MemoryBackend) Increment(ctx context.Context, key string, delta int64, ttl time.Duration) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if err := validKey(key); err != nil {
		return 0, err
	}
	if ttl <= 0 {
		return 0, ErrInvalidTTL
	}
	return m.memory.Increment(key, delta, ttl)
}
func (m *MemoryBackend) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validKey(key); err != nil {
		return err
	}
	m.memory.Delete(key)
	return nil
}

// Alias binds a backend to an explicit deployment/application namespace and
// version. Change Version to invalidate a generation without a global flush.
type Alias struct {
	Backend            Backend
	Namespace, Version string
}

// Registry is immutable after construction and safe for concurrent lookup.
type Registry struct{ clients map[string]*Client }
type Client struct {
	backend Backend
	prefix  string
}

func NewRegistry(aliases map[string]Alias) (*Registry, error) {
	r := &Registry{clients: make(map[string]*Client, len(aliases))}
	for name, a := range aliases {
		if name == "" || a.Backend == nil || a.Namespace == "" || a.Version == "" {
			return nil, fmt.Errorf("cache alias %q requires a name, backend, namespace and version", name)
		}
		// Length framing prevents ambiguous namespace/version/alias boundaries.
		prefix := fmt.Sprintf("%d:%s%d:%s%d:%s", len(a.Namespace), a.Namespace, len(a.Version), a.Version, len(name), name)
		r.clients[name] = &Client{backend: a.Backend, prefix: prefix}
	}
	return r, nil
}
func (r *Registry) Lookup(name string) (*Client, error) {
	c, ok := r.clients[name]
	if !ok {
		return nil, fmt.Errorf("unknown cache alias %q", name)
	}
	return c, nil
}
func (c *Client) key(key string) (string, error) {
	if err := validKey(key); err != nil {
		return "", err
	}
	var sum [sha256.Size]byte
	if total := len(c.prefix) + len(key); total <= 256 {
		var buf [256]byte
		n := copy(buf[:], c.prefix)
		copy(buf[n:], key)
		sum = sha256.Sum256(buf[:total])
	} else {
		h := sha256.New()
		_, _ = io.WriteString(h, c.prefix)
		_, _ = io.WriteString(h, key)
		h.Sum(sum[:0])
	}
	return backendKey(sum), nil
}

func backendKey(sum [sha256.Size]byte) string {
	var out [8 + sha256.Size*2]byte
	copy(out[:8], "cicadel:")
	hex.Encode(out[8:], sum[:])
	return string(out[:])
}
func (c *Client) Get(ctx context.Context, key string) ([]byte, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	k, err := c.key(key)
	if err != nil {
		return nil, false, err
	}
	return c.get(ctx, k)
}

func (c *Client) get(ctx context.Context, k string) ([]byte, bool, error) {
	v, ok, err := c.backend.Get(ctx, k)
	if err != nil {
		return nil, false, fmt.Errorf("cache get: %w", err)
	}
	if !ok {
		return nil, false, nil
	}
	if _, owned := c.backend.(*MemoryBackend); owned {
		return v, true, nil
	}
	return append([]byte(nil), v...), true, nil
}
func (c *Client) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	k, err := c.key(key)
	if err != nil {
		return err
	}
	if ttl <= 0 {
		return ErrInvalidTTL
	}
	payload := value
	if _, owned := c.backend.(*MemoryBackend); !owned {
		payload = append([]byte(nil), value...)
	}
	if err = c.backend.Set(ctx, k, payload, ttl); err != nil {
		return fmt.Errorf("cache set: %w", err)
	}
	return nil
}
func (c *Client) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	k, err := c.key(key)
	if err != nil {
		return err
	}
	if err = c.backend.Delete(ctx, k); err != nil {
		return fmt.Errorf("cache delete: %w", err)
	}
	return nil
}

// Increment atomically adds delta to the counter at key; see Counter. It returns
// ErrCounterUnsupported when the alias backend does not implement Counter.
func (c *Client) Increment(ctx context.Context, key string, delta int64, ttl time.Duration) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	k, err := c.key(key)
	if err != nil {
		return 0, err
	}
	return c.increment(ctx, k, delta, ttl)
}

func (c *Client) increment(ctx context.Context, k string, delta int64, ttl time.Duration) (int64, error) {
	if ttl <= 0 {
		return 0, ErrInvalidTTL
	}
	counter, ok := c.backend.(Counter)
	if !ok {
		return 0, ErrCounterUnsupported
	}
	n, err := counter.Increment(ctx, k, delta, ttl)
	if err != nil {
		return 0, fmt.Errorf("cache increment: %w", err)
	}
	return n, nil
}

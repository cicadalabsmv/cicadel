package cache

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/cache/internal/ownership"
)

// Adder is an optional Backend extension for atomic set-if-absent writes.
// Add stores value at key with ttl only when key does not already exist or is
// expired. It returns true if stored and false if an unexpired entry exists.
type Adder interface {
	Add(ctx context.Context, key string, value []byte, ttl time.Duration) (bool, error)
}

// Toucher is an optional Backend extension that refreshes the expiry of an
// existing unexpired key without modifying its value. It returns true if the
// key was found and updated, or false if missing or expired.
type Toucher interface {
	Touch(ctx context.Context, key string, ttl time.Duration) (bool, error)
}

// Batcher is an optional Backend extension for multi-key operations.
// Implementations must validate every key (and ttl on SetMany) before mutating
// state, honor context cancellation, and preserve byte-slice ownership.
type Batcher interface {
	GetMany(ctx context.Context, keys []string) (map[string][]byte, error)
	SetMany(ctx context.Context, items map[string][]byte, ttl time.Duration) error
	DeleteMany(ctx context.Context, keys []string) error
}

// ErrAddUnsupported is returned by Client.Add when the alias backend does not
// implement Adder.
var ErrAddUnsupported = errors.New("cache backend does not support atomic add")

// ErrTouchUnsupported is returned by Client.Touch when the alias backend does
// not implement Toucher.
var ErrTouchUnsupported = errors.New("cache backend does not support touch")

var (
	_ Backend = (*MemoryBackend)(nil)
	_ Counter = (*MemoryBackend)(nil)
	_ Adder   = (*MemoryBackend)(nil)
	_ Toucher = (*MemoryBackend)(nil)
	_ Batcher = (*MemoryBackend)(nil)
)

// Add implements Adder on MemoryBackend.
func (m *MemoryBackend) Add(ctx context.Context, key string, value []byte, ttl time.Duration) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if err := validKey(key); err != nil {
		return false, err
	}
	if ttl <= 0 {
		return false, ErrInvalidTTL
	}
	return m.memory.Add(key, value, ttl)
}

// Touch implements Toucher on MemoryBackend.
func (m *MemoryBackend) Touch(ctx context.Context, key string, ttl time.Duration) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if err := validKey(key); err != nil {
		return false, err
	}
	if ttl <= 0 {
		return false, ErrInvalidTTL
	}
	return m.memory.Touch(key, ttl)
}

// GetMany implements Batcher on MemoryBackend.
func (m *MemoryBackend) GetMany(ctx context.Context, keys []string) (map[string][]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for _, k := range keys {
		if err := validKey(k); err != nil {
			return nil, err
		}
	}
	return m.memory.GetMany(keys), nil
}

// SetMany implements Batcher on MemoryBackend.
func (m *MemoryBackend) SetMany(ctx context.Context, items map[string][]byte, ttl time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if ttl <= 0 {
		return ErrInvalidTTL
	}
	for k := range items {
		if err := validKey(k); err != nil {
			return err
		}
	}
	return m.memory.SetMany(items, ttl)
}

// DeleteMany implements Batcher on MemoryBackend.
func (m *MemoryBackend) DeleteMany(ctx context.Context, keys []string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, k := range keys {
		if err := validKey(k); err != nil {
			return err
		}
	}
	m.memory.DeleteMany(keys)
	return nil
}

// Add atomically stores value at key for ttl only if key does not exist or is
// expired; see Adder. It returns ErrAddUnsupported when the alias backend does
// not implement Adder.
func (c *Client) Add(ctx context.Context, key string, value []byte, ttl time.Duration) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	k, err := c.key(key)
	if err != nil {
		return false, err
	}
	if ttl <= 0 {
		return false, ErrInvalidTTL
	}
	adder, ok := c.backend.(Adder)
	if !ok {
		return false, ErrAddUnsupported
	}
	payload := value
	if _, owned := c.backend.(*MemoryBackend); !owned {
		payload = append([]byte(nil), value...)
	}
	added, err := adder.Add(ctx, k, payload, ttl)
	if err != nil {
		return false, fmt.Errorf("cache add: %w", err)
	}
	return added, nil
}

// Touch refreshes the expiry of key to ttl from now without changing its value;
// see Toucher. It returns ErrTouchUnsupported when the alias backend does not
// implement Toucher.
func (c *Client) Touch(ctx context.Context, key string, ttl time.Duration) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	k, err := c.key(key)
	if err != nil {
		return false, err
	}
	if ttl <= 0 {
		return false, ErrInvalidTTL
	}
	toucher, ok := c.backend.(Toucher)
	if !ok {
		return false, ErrTouchUnsupported
	}
	touched, err := toucher.Touch(ctx, k, ttl)
	if err != nil {
		return false, fmt.Errorf("cache touch: %w", err)
	}
	return touched, nil
}

// GetMany fetches multiple logical keys in one batch when the backend
// implements Batcher, or falls back to sequential Get calls otherwise.
// Missing keys are omitted from the returned map; returned slices are copies.
func (c *Client) GetMany(ctx context.Context, keys []string) (map[string][]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(keys) == 0 {
		return map[string][]byte{}, nil
	}
	hashedToLogical := make(map[string]string, len(keys))
	hashedKeys := make([]string, 0, len(keys))
	for _, logical := range keys {
		hk, err := c.key(logical)
		if err != nil {
			return nil, err
		}
		if _, seen := hashedToLogical[hk]; !seen {
			hashedToLogical[hk] = logical
			hashedKeys = append(hashedKeys, hk)
		}
	}
	if batcher, ok := c.backend.(Batcher); ok {
		raw, err := batcher.GetMany(ctx, hashedKeys)
		if err != nil {
			return nil, fmt.Errorf("cache get many: %w", err)
		}
		owned := ownership.OwnsBatch(batcher)
		out := make(map[string][]byte, len(raw))
		for hk, v := range raw {
			if logical, exists := hashedToLogical[hk]; exists {
				if owned && len(v) > 0 {
					out[logical] = v
				} else {
					out[logical] = append([]byte(nil), v...)
				}
			}
		}
		return out, nil
	}
	out := make(map[string][]byte, len(hashedKeys))
	for _, hk := range hashedKeys {
		v, ok, err := c.backend.Get(ctx, hk)
		if err != nil {
			return nil, fmt.Errorf("cache get many: %w", err)
		}
		if ok {
			out[hashedToLogical[hk]] = append([]byte(nil), v...)
		}
	}
	return out, nil
}

// SetMany stores multiple logical key/value pairs with ttl using Batcher when
// supported, or sequential Set calls otherwise. All keys and ttl are validated
// before writing any entry.
func (c *Client) SetMany(ctx context.Context, items map[string][]byte, ttl time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if ttl <= 0 {
		return ErrInvalidTTL
	}
	if len(items) == 0 {
		return nil
	}
	_, owned := c.backend.(*MemoryBackend)
	framed := make(map[string][]byte, len(items))
	for logical, v := range items {
		hk, err := c.key(logical)
		if err != nil {
			return err
		}
		if owned {
			framed[hk] = v
		} else {
			framed[hk] = append([]byte(nil), v...)
		}
	}
	if batcher, ok := c.backend.(Batcher); ok {
		if err := batcher.SetMany(ctx, framed, ttl); err != nil {
			return fmt.Errorf("cache set many: %w", err)
		}
		return nil
	}
	for hk, v := range framed {
		if err := c.backend.Set(ctx, hk, v, ttl); err != nil {
			return fmt.Errorf("cache set many: %w", err)
		}
	}
	return nil
}

// DeleteMany removes multiple logical keys using Batcher when supported, or
// sequential Delete calls otherwise. All keys are validated before deleting.
func (c *Client) DeleteMany(ctx context.Context, keys []string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(keys) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(keys))
	hashedKeys := make([]string, 0, len(keys))
	for _, logical := range keys {
		hk, err := c.key(logical)
		if err != nil {
			return err
		}
		if _, dup := seen[hk]; !dup {
			seen[hk] = struct{}{}
			hashedKeys = append(hashedKeys, hk)
		}
	}
	if batcher, ok := c.backend.(Batcher); ok {
		if err := batcher.DeleteMany(ctx, hashedKeys); err != nil {
			return fmt.Errorf("cache delete many: %w", err)
		}
		return nil
	}
	for _, hk := range hashedKeys {
		if err := c.backend.Delete(ctx, hk); err != nil {
			return fmt.Errorf("cache delete many: %w", err)
		}
	}
	return nil
}

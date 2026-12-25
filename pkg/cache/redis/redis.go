// Package redis implements cache.Backend and cache.Counter on a Redis server
// shared by every application process, and provides a Redis session store.
//
// Select it by setting CICADEL_CACHE_URL to a redis:// or rediss:// URL;
// Application.Cache then returns a *Backend. Construct one directly with Open
// or New when an application manages its own client.
package redis

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"time"

	"github.com/alexedwards/scs/goredisstore"
	"github.com/alexedwards/scs/v2"
	"github.com/cicadalabsmv/cicadel/pkg/cache"
	"github.com/cicadalabsmv/cicadel/pkg/cache/internal/ownership"
	goredis "github.com/redis/go-redis/v9"
)

// PrefixParam is the URL query parameter that sets the key prefix, as in
// redis://host:6379/0?prefix=myapp:. It is removed before the URL reaches the
// Redis client, which accepts the remaining go-redis query options.
const PrefixParam = "prefix"

// Backend stores cache entries in Redis under a key prefix. It is safe for
// concurrent use. Entries are written with millisecond expiry, so a TTL below
// one millisecond rounds up to one millisecond.
type Backend struct {
	client *goredis.Client
	prefix string
}

func init() { ownership.RegisterBatch[*Backend]() }

var (
	_ cache.Backend = (*Backend)(nil)
	_ cache.Counter = (*Backend)(nil)
	_ cache.Adder   = (*Backend)(nil)
	_ cache.Toucher = (*Backend)(nil)
	_ cache.Batcher = (*Backend)(nil)
)

// Open parses a redis:// or rediss:// URL, including go-redis query options
// such as dial_timeout and the optional prefix parameter, and returns a
// Backend that owns its client. Connections opened with rediss:// enforce
// TLS 1.3 (with Go's default hybrid ML-KEM key exchange). Open does not
// contact the server; call Ping to check connectivity. Close releases the
// client.
func Open(rawURL string) (*Backend, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, errors.New("redis cache URL is invalid")
	}
	if u.Scheme != "redis" && u.Scheme != "rediss" {
		return nil, errors.New("redis cache URL must use redis:// or rediss://")
	}
	q := u.Query()
	prefix := q.Get(PrefixParam)
	q.Del(PrefixParam)
	u.RawQuery = q.Encode()
	opts, err := goredis.ParseURL(u.String())
	if err != nil {
		// go-redis errors may echo the URL; never include credentials.
		return nil, errors.New("redis cache URL has invalid options")
	}
	if opts.TLSConfig != nil {
		opts.TLSConfig.MinVersion = tls.VersionTLS13
	}
	return New(goredis.NewClient(opts), prefix), nil
}

// New returns a Backend that uses client and prepends prefix to every key.
// Use a distinct prefix per application sharing one Redis database. Closing
// the Backend closes client.
func New(client *goredis.Client, prefix string) *Backend {
	return &Backend{client: client, prefix: prefix}
}

// Client returns the underlying go-redis client.
func (b *Backend) Client() *goredis.Client { return b.client }

// Prefix returns the key prefix.
func (b *Backend) Prefix() string { return b.prefix }

// Ping checks that the server is reachable, for readiness checks.
func (b *Backend) Ping(ctx context.Context) error { return b.client.Ping(ctx).Err() }

// Close closes the client and its connection pool.
func (b *Backend) Close() error { return b.client.Close() }

func (b *Backend) key(key string) (string, error) {
	if len(key) == 0 || len(key) > 1024 {
		return "", cache.ErrInvalidKey
	}
	return b.prefix + key, nil
}

// milliseconds rounds ttl up to whole milliseconds, Redis's expiry precision.
func milliseconds(ttl time.Duration) int64 {
	return int64((ttl + time.Millisecond - 1) / time.Millisecond)
}

// Get returns the value at key. A missing or expired key is a miss, not an error.
func (b *Backend) Get(ctx context.Context, key string) ([]byte, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	k, err := b.key(key)
	if err != nil {
		return nil, false, err
	}
	v, err := b.client.Get(ctx, k).Bytes()
	if errors.Is(err, goredis.Nil) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return v, true, nil
}

// Set stores value at key with a positive ttl, replacing any existing entry.
func (b *Backend) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	k, err := b.key(key)
	if err != nil {
		return err
	}
	if ttl <= 0 {
		return cache.ErrInvalidTTL
	}
	return b.client.Set(ctx, k, value, time.Duration(milliseconds(ttl))*time.Millisecond).Err()
}

// Delete removes key. Deleting a missing key succeeds.
func (b *Backend) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	k, err := b.key(key)
	if err != nil {
		return err
	}
	return b.client.Del(ctx, k).Err()
}

// incrementScript adds to the counter and sets the expiry only when the key
// has none, which is the case exactly when INCRBY created it. Running both in
// one script makes the step atomic.
var incrementScript = goredis.NewScript(`
local n = redis.call('INCRBY', KEYS[1], ARGV[1])
if redis.call('PTTL', KEYS[1]) == -1 then
  redis.call('PEXPIRE', KEYS[1], ARGV[2])
end
return n
`)

// Increment implements cache.Counter: it atomically adds delta to the decimal
// integer at key. A missing or expired key starts from zero and expires after
// ttl; an existing key keeps its expiry. A non-integer value is an error.
func (b *Backend) Increment(ctx context.Context, key string, delta int64, ttl time.Duration) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	k, err := b.key(key)
	if err != nil {
		return 0, err
	}
	if ttl <= 0 {
		return 0, cache.ErrInvalidTTL
	}
	n, err := incrementScript.Run(ctx, b.client, []string{k}, delta, milliseconds(ttl)).Int64()
	if err != nil {
		return 0, fmt.Errorf("redis increment: %w", err)
	}
	return n, nil
}

// Add implements cache.Adder: it atomically stores value at key for ttl only
// when key is absent or expired.
func (b *Backend) Add(ctx context.Context, key string, value []byte, ttl time.Duration) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	k, err := b.key(key)
	if err != nil {
		return false, err
	}
	if ttl <= 0 {
		return false, cache.ErrInvalidTTL
	}
	ok, err := b.client.SetNX(ctx, k, value, time.Duration(milliseconds(ttl))*time.Millisecond).Result()
	if err != nil {
		return false, fmt.Errorf("redis add: %w", err)
	}
	return ok, nil
}

// Touch implements cache.Toucher: it refreshes the expiry of key to ttl from
// now without modifying its value.
func (b *Backend) Touch(ctx context.Context, key string, ttl time.Duration) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	k, err := b.key(key)
	if err != nil {
		return false, err
	}
	if ttl <= 0 {
		return false, cache.ErrInvalidTTL
	}
	ok, err := b.client.PExpire(ctx, k, time.Duration(milliseconds(ttl))*time.Millisecond).Result()
	if err != nil {
		return false, fmt.Errorf("redis touch: %w", err)
	}
	return ok, nil
}

// GetMany implements cache.Batcher using Redis MGET with the backend prefix.
func (b *Backend) GetMany(ctx context.Context, keys []string) (map[string][]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	prefixed := make([]string, len(keys))
	for i, key := range keys {
		k, err := b.key(key)
		if err != nil {
			return nil, err
		}
		prefixed[i] = k
	}
	if len(keys) == 0 {
		return map[string][]byte{}, nil
	}
	vals, err := b.client.MGet(ctx, prefixed...).Result()
	if err != nil {
		return nil, fmt.Errorf("redis get many: %w", err)
	}
	out := make(map[string][]byte, len(keys))
	for i, raw := range vals {
		if raw == nil {
			continue
		}
		switch v := raw.(type) {
		case string:
			out[keys[i]] = []byte(v)
		case []byte:
			out[keys[i]] = append([]byte(nil), v...)
		default:
			return nil, fmt.Errorf("redis get many: unexpected value type %T", raw)
		}
	}
	return out, nil
}

// SetMany implements cache.Batcher using a Redis pipeline of SET commands.
func (b *Backend) SetMany(ctx context.Context, items map[string][]byte, ttl time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if ttl <= 0 {
		return cache.ErrInvalidTTL
	}
	type pair struct {
		key string
		val []byte
	}
	pairs := make([]pair, 0, len(items))
	for key, val := range items {
		k, err := b.key(key)
		if err != nil {
			return err
		}
		pairs = append(pairs, pair{key: k, val: val})
	}
	if len(pairs) == 0 {
		return nil
	}
	expiry := time.Duration(milliseconds(ttl)) * time.Millisecond
	pipe := b.client.Pipeline()
	for _, p := range pairs {
		pipe.Set(ctx, p.key, p.val, expiry)
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return fmt.Errorf("redis set many: %w", err)
	}
	return nil
}

// DeleteMany implements cache.Batcher using variadic DEL commands of up to 1,000 keys.
func (b *Backend) DeleteMany(ctx context.Context, keys []string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	prefixed := make([]string, len(keys))
	for i, key := range keys {
		k, err := b.key(key)
		if err != nil {
			return err
		}
		prefixed[i] = k
	}
	for chunk := range slices.Chunk(prefixed, 1000) {
		if err := b.client.Del(ctx, chunk...).Err(); err != nil {
			return fmt.Errorf("redis delete many: %w", err)
		}
	}
	return nil
}

// SessionStore returns an scs session store on the same client for
// security.NewSessions. Sessions live under the backend prefix followed by
// "session:", apart from cache keys. Configure the server without key
// eviction (maxmemory-policy noeviction) so sessions end only by expiry or
// logout.
func (b *Backend) SessionStore() scs.Store {
	return goredisstore.NewWithPrefix(b.client, b.prefix+"session:")
}

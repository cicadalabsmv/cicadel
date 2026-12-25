package redis

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/cicadalabsmv/cicadel/pkg/cache"
	"github.com/cicadalabsmv/cicadel/pkg/cache/cachetest"
	"github.com/cicadalabsmv/cicadel/pkg/security"
)

func open(t testing.TB, prefix string) (*Backend, *miniredis.Miniredis) {
	t.Helper()
	server := miniredis.RunT(t)
	// Outage assertions need a real failed connection, without retry backoff.
	b, err := Open("redis://" + server.Addr() + "/0?max_retries=-1&prefix=" + prefix)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	return b, server
}

func TestBackendContract(t *testing.T) {
	b, server := open(t, "app:")
	ctx := context.Background()
	if err := b.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	if v, ok, err := b.Get(ctx, "missing"); v != nil || ok || err != nil {
		t.Fatalf("miss: %q %v %v", v, ok, err)
	}
	input := []byte("value")
	if err := b.Set(ctx, "k", input, time.Second); err != nil {
		t.Fatal(err)
	}
	input[0] = 'X'
	v, ok, err := b.Get(ctx, "k")
	if string(v) != "value" || !ok || err != nil {
		t.Fatalf("get %q %v %v", v, ok, err)
	}
	if !server.Exists("app:k") {
		t.Fatal("prefix not applied")
	}
	if err := b.Set(ctx, "empty", nil, time.Minute); err != nil {
		t.Fatal(err)
	}
	if v, ok, err := b.Get(ctx, "empty"); len(v) != 0 || !ok || err != nil {
		t.Fatal("empty value treated as miss")
	}
	// Expiry happens at the TTL boundary.
	server.FastForward(999 * time.Millisecond)
	if _, ok, _ := b.Get(ctx, "k"); !ok {
		t.Fatal("expired early")
	}
	server.FastForward(time.Millisecond)
	if _, ok, _ := b.Get(ctx, "k"); ok {
		t.Fatal("not expired at TTL")
	}
	// Sub-millisecond TTLs round up instead of failing or persisting forever.
	if err := b.Set(ctx, "tiny", []byte("x"), time.Microsecond); err != nil {
		t.Fatal(err)
	}
	if ttl := server.TTL("app:tiny"); ttl != time.Millisecond {
		t.Fatalf("ttl %v", ttl)
	}
	if err := b.Delete(ctx, "empty"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := b.Get(ctx, "empty"); ok {
		t.Fatal("delete failed")
	}
	if err := b.Delete(ctx, "empty"); err != nil {
		t.Fatal("deleting a missing key must succeed", err)
	}
	for _, key := range []string{"", strings.Repeat("x", 1025)} {
		if _, _, err := b.Get(ctx, key); !errors.Is(err, cache.ErrInvalidKey) {
			t.Fatal(err)
		}
		if err := b.Set(ctx, key, nil, time.Second); !errors.Is(err, cache.ErrInvalidKey) {
			t.Fatal(err)
		}
		if err := b.Delete(ctx, key); !errors.Is(err, cache.ErrInvalidKey) {
			t.Fatal(err)
		}
	}
	if err := b.Set(ctx, "k", nil, 0); !errors.Is(err, cache.ErrInvalidTTL) {
		t.Fatal(err)
	}
	if _, err := b.Increment(ctx, "k", 1, -time.Second); !errors.Is(err, cache.ErrInvalidTTL) {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, err := b.Get(canceled, "k"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := b.Set(canceled, "k", nil, time.Second); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := b.Delete(canceled, "k"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := b.Increment(canceled, "k", 1, time.Second); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestOutageIsAnError(t *testing.T) {
	t.Parallel()
	b, server := open(t, "")
	server.Close()
	ctx := context.Background()
	if v, ok, err := b.Get(ctx, "k"); v != nil || ok || err == nil {
		t.Fatalf("outage reported as %q %v %v", v, ok, err)
	}
	if err := b.Set(ctx, "k", nil, time.Second); err == nil {
		t.Fatal("outage hidden")
	}
	if _, err := b.Increment(ctx, "k", 1, time.Second); err == nil {
		t.Fatal("outage hidden")
	}
}

func TestCounterIsAtomicAndKeepsFirstExpiry(t *testing.T) {
	b, server := open(t, "app:")
	r, err := cache.NewRegistry(map[string]cache.Alias{"limits": {Backend: b, Namespace: "app", Version: "1"}})
	if err != nil {
		t.Fatal(err)
	}
	c, _ := r.Lookup("limits")
	ctx := context.Background()
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 10 {
				if _, err := c.Increment(ctx, "hits", 1, time.Minute); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
	if v, ok, err := c.Get(ctx, "hits"); string(v) != "200" || !ok || err != nil {
		t.Fatalf("get %q %v %v", v, ok, err)
	}
	server.FastForward(59 * time.Second)
	if n, err := c.Increment(ctx, "hits", 2, time.Hour); n != 202 || err != nil {
		t.Fatal(n, err)
	}
	server.FastForward(time.Second)
	if n, err := c.Increment(ctx, "hits", 1, time.Minute); n != 1 || err != nil {
		t.Fatal("expired counter must restart", n, err)
	}
	if err := c.Set(ctx, "text", []byte("abc"), time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Increment(ctx, "text", 1, time.Minute); err == nil {
		t.Fatal("non-integer value incremented")
	}
}

func TestPrefixIsolation(t *testing.T) {
	server := miniredis.RunT(t)
	a, err := Open("redis://" + server.Addr() + "?prefix=a:")
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := Open("redis://" + server.Addr() + "?prefix=b:")
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	ctx := context.Background()
	if err := a.Set(ctx, "k", []byte("a"), time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := b.Get(ctx, "k"); ok || err != nil {
		t.Fatal("prefix leak", ok, err)
	}
	if _, err := b.Increment(ctx, "k", 1, time.Minute); err != nil {
		t.Fatal(err)
	}
	if v, _, _ := a.Get(ctx, "k"); string(v) != "a" {
		t.Fatalf("other prefix overwrote value: %q", v)
	}
	if a.Prefix() != "a:" || a.Client() == nil {
		t.Fatal("accessors")
	}
}

func TestOpenRejectsBadURLsWithoutEchoingThem(t *testing.T) {
	for _, raw := range []string{"memcached://u:secret@host", "redis://u:secret@host?bogus=1", "://secret"} {
		if _, err := Open(raw); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatalf("%q: %v", raw, err)
		}
	}
	b, err := Open("rediss://u:pw@cache.internal:6380/2?dial_timeout=2s")
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	opts := b.Client().Options()
	if opts.TLSConfig == nil || opts.DB != 2 || opts.DialTimeout != 2*time.Second || b.Prefix() != "" {
		t.Fatalf("options not applied: %+v", opts)
	}
}

func TestOpenTLSConfig(t *testing.T) {
	secure, err := Open("rediss://u:pw@cache.internal:6380/2?dial_timeout=2s")
	if err != nil {
		t.Fatal(err)
	}
	defer secure.Close()
	secureOpts := secure.Client().Options()
	if secureOpts.TLSConfig == nil {
		t.Fatal("rediss:// did not configure TLSConfig")
	}
	if secureOpts.TLSConfig.MinVersion != tls.VersionTLS13 {
		t.Fatalf("rediss:// MinVersion = %#x, want TLS 1.3 (%#x)", secureOpts.TLSConfig.MinVersion, tls.VersionTLS13)
	}
	if secureOpts.TLSConfig.ServerName != "cache.internal" {
		t.Fatalf("rediss:// ServerName = %q, want cache.internal", secureOpts.TLSConfig.ServerName)
	}

	plain, err := Open("redis://cache.internal:6379/0")
	if err != nil {
		t.Fatal(err)
	}
	defer plain.Close()
	if plain.Client().Options().TLSConfig != nil {
		t.Fatalf("redis:// unexpectedly configured TLSConfig: %+v", plain.Client().Options().TLSConfig)
	}
}

func TestSessionStore(t *testing.T) {
	b, server := open(t, "app:")
	sessions := security.NewSessions(b.SessionStore(), true)
	ctx, err := sessions.Load(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if err := sessions.Login(ctx, 42); err != nil {
		t.Fatal(err)
	}
	token, _, err := sessions.Commit(ctx)
	if err != nil {
		t.Fatal(err)
	}
	keys := server.Keys()
	if len(keys) != 1 || !strings.HasPrefix(keys[0], "app:session:") || strings.Contains(keys[0], token) {
		t.Fatalf("session keys %v", keys)
	}
	loaded, err := sessions.Load(context.Background(), token)
	if err != nil {
		t.Fatal(err)
	}
	if sessions.UserID(loaded) != 42 {
		t.Fatal("session not restored from redis")
	}
}

func TestRedisBackendConformance(t *testing.T) {
	cachetest.Run(t, func(t *testing.T) (cache.Backend, func(time.Duration)) {
		t.Helper()
		b, server := open(t, "conformance:")
		return b, server.FastForward
	})
}

func TestOpsPrefixAndOutage(t *testing.T) {
	t.Parallel()
	b, server := open(t, "app:")
	ctx := context.Background()

	if added, err := b.Add(ctx, "addk", []byte("v"), time.Microsecond); err != nil || !added {
		t.Fatalf("Add: (%v, %v)", added, err)
	}
	if !server.Exists("app:addk") || server.TTL("app:addk") != time.Millisecond {
		t.Fatalf("prefix or sub-ms TTL not applied on Add: exists=%v ttl=%v", server.Exists("app:addk"), server.TTL("app:addk"))
	}
	if touched, err := b.Touch(ctx, "addk", time.Second); err != nil || !touched {
		t.Fatalf("Touch: (%v, %v)", touched, err)
	}
	if err := b.SetMany(ctx, map[string][]byte{"m1": []byte("1"), "m2": []byte("2")}, time.Minute); err != nil {
		t.Fatalf("SetMany: %v", err)
	}
	if !server.Exists("app:m1") || !server.Exists("app:m2") {
		t.Fatal("prefix not applied on SetMany")
	}
	if err := b.DeleteMany(ctx, []string{"m1"}); err != nil {
		t.Fatalf("DeleteMany: %v", err)
	}
	if server.Exists("app:m1") || !server.Exists("app:m2") {
		t.Fatal("DeleteMany did not respect prefix")
	}

	server.Close()
	if _, err := b.Add(ctx, "x", []byte("v"), time.Second); err == nil {
		t.Fatal("Add outage hidden")
	}
	if _, err := b.Touch(ctx, "x", time.Second); err == nil {
		t.Fatal("Touch outage hidden")
	}
	if _, err := b.GetMany(ctx, []string{"x"}); err == nil {
		t.Fatal("GetMany outage hidden")
	}
	if err := b.SetMany(ctx, map[string][]byte{"x": []byte("v")}, time.Second); err == nil {
		t.Fatal("SetMany outage hidden")
	}
	if err := b.DeleteMany(ctx, []string{"x"}); err == nil {
		t.Fatal("DeleteMany outage hidden")
	}
}

func TestDeleteManyChunks(t *testing.T) {
	b, server := open(t, "app:")
	if err := b.Ping(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ keys, commands int }{{0, 0}, {3, 1}, {1000, 1}, {1001, 2}, {2001, 3}} {
		t.Run(fmt.Sprint(tc.keys), func(t *testing.T) {
			keys := batchKeys(tc.keys)
			for _, key := range keys {
				if err := server.Set("app:"+key, "value"); err != nil {
					t.Fatal(err)
				}
			}
			before := server.CommandCount()
			if err := b.DeleteMany(t.Context(), keys); err != nil {
				t.Fatal(err)
			}
			if n := server.CommandCount() - before; n != tc.commands {
				t.Fatalf("sent %d commands, want %d", n, tc.commands)
			}
			if n := len(server.Keys()); n != 0 {
				t.Fatalf("%d keys left after delete", n)
			}
		})
	}
}

func TestDeleteManyValidatesBeforeFirstChunk(t *testing.T) {
	b, server := open(t, "app:")
	keys := batchKeys(1000)
	if err := server.Set("app:"+keys[0], "keep"); err != nil {
		t.Fatal(err)
	}
	if err := b.DeleteMany(t.Context(), append(keys, "")); !errors.Is(err, cache.ErrInvalidKey) {
		t.Fatalf("invalid key in second chunk: %v", err)
	}
	if !server.Exists("app:" + keys[0]) {
		t.Fatal("deleted first chunk before validating all keys")
	}
}

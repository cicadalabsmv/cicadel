package ratelimit_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/cache"
	"github.com/cicadalabsmv/cicadel/pkg/middleware/ratelimit"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func memoryClient(t *testing.T, backend cache.Backend) *cache.Client {
	t.Helper()
	if backend == nil {
		b, err := cache.NewMemoryBackend(1000, 64)
		if err != nil {
			t.Fatal(err)
		}
		backend = b
	}
	r, err := cache.NewRegistry(map[string]cache.Alias{"limits": {Backend: backend, Namespace: "test", Version: "1"}})
	if err != nil {
		t.Fatal(err)
	}
	c, err := r.Lookup("limits")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func ok(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }

// serve runs a real Application behind httptest.NewServer, trusting the
// loopback peer as a proxy so tests choose the client IP with X-Forwarded-For.
func serve(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()
	s := apptest.Settings()
	s.AllowedHosts = []string{"127.0.0.1"}
	s.TrustedProxies = []string{"127.0.0.1"}
	app := apptest.New(t, s, []cicadel.App{{Name: "api", Routes: []urls.Route{
		{Method: "GET", Path: "/limited", Name: "api:limited", Handler: h},
		urls.Path("GET", "/open", "api:open", ok),
	}}})
	server := httptest.NewServer(app)
	t.Cleanup(server.Close)
	return server
}

func get(t *testing.T, server *httptest.Server, path, ip string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest("GET", server.URL+path, nil)
	if ip != "" {
		req.Header.Set("X-Forwarded-For", ip)
	}
	res, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, res.Body)
	res.Body.Close()
	return res
}

func TestFixedWindowPerIPThroughApplication(t *testing.T) {
	clk := &clock{now: time.Unix(999_960, 0).Add(15 * time.Second)}
	limiter, err := ratelimit.New(ratelimit.Config{Cache: memoryClient(t, nil), Name: "api", Limit: 2, Window: time.Minute, Now: clk.Now})
	if err != nil {
		t.Fatal(err)
	}
	server := serve(t, limiter.Middleware(http.HandlerFunc(ok)))
	for i, want := range []string{"1", "0"} {
		res := get(t, server, "/limited", "203.0.113.7")
		if res.StatusCode != 200 || res.Header.Get("RateLimit-Remaining") != want {
			t.Fatalf("request %d: %d remaining %q", i, res.StatusCode, res.Header.Get("RateLimit-Remaining"))
		}
		if res.Header.Get("RateLimit-Limit") != "2" || res.Header.Get("RateLimit-Policy") != "2;w=60" {
			t.Fatal(res.Header)
		}
	}
	res := get(t, server, "/limited", "203.0.113.7")
	if res.StatusCode != http.StatusTooManyRequests || res.Header.Get("Retry-After") != "45" || res.Header.Get("RateLimit-Reset") != "45" {
		t.Fatalf("over limit: %d %v", res.StatusCode, res.Header)
	}
	if res := get(t, server, "/limited", "203.0.113.8"); res.StatusCode != 200 {
		t.Fatal("another client IP shares the limit", res.StatusCode)
	}
	if res := get(t, server, "/open", "203.0.113.7"); res.StatusCode != 200 || res.Header.Get("RateLimit-Limit") != "" {
		t.Fatal("unlimited route limited", res.StatusCode)
	}
	clk.Add(45 * time.Second)
	if res := get(t, server, "/limited", "203.0.113.7"); res.StatusCode != 200 {
		t.Fatal("new window still limited", res.StatusCode)
	}
	// IPv6 clients in one /64 share a counter.
	get(t, server, "/limited", "2001:db8::1")
	get(t, server, "/limited", "2001:db8::2")
	if res := get(t, server, "/limited", "2001:db8::3"); res.StatusCode != http.StatusTooManyRequests {
		t.Fatal("IPv6 /64 not grouped", res.StatusCode)
	}
}

func TestSlidingWindowWeightsPreviousWindow(t *testing.T) {
	clk := &clock{now: time.Unix(1_000_000, 0)}
	limiter, _ := ratelimit.New(ratelimit.Config{Cache: memoryClient(t, nil), Name: "s", Limit: 4, Window: 10 * time.Second, Sliding: true, Now: clk.Now})
	ctx := context.Background()
	for range 4 {
		if r, err := limiter.Allow(ctx, "k"); !r.Allowed || err != nil {
			t.Fatal(r, err)
		}
	}
	// 25% into the next window, 75% of the previous 4 still count: 3 + 1.
	clk.Add(12500 * time.Millisecond)
	if r, _ := limiter.Allow(ctx, "k"); !r.Allowed || r.Remaining != 0 {
		t.Fatal("first request after boundary", r)
	}
	if r, _ := limiter.Allow(ctx, "k"); r.Allowed {
		t.Fatal("sliding window allowed a boundary burst", r)
	}
	clk.Add(7500 * time.Millisecond)
	if r, _ := limiter.Allow(ctx, "k"); !r.Allowed {
		t.Fatal("previous window should have decayed", r)
	}
}

type brokenBackend struct{ cache.Backend }

func (brokenBackend) Increment(context.Context, string, int64, time.Duration) (int64, error) {
	return 0, errors.New("down")
}

func TestUserKeyOnLimitAndErrors(t *testing.T) {
	byUser := func(r *http.Request) (string, bool) {
		u := r.Header.Get("X-User")
		return u, u != ""
	}
	limiter, _ := ratelimit.New(ratelimit.Config{
		Cache: memoryClient(t, nil), Name: "user", Limit: 1, Window: time.Minute, Key: byUser,
		OnLimit: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, "slow down")
		}),
	})
	b, _ := cache.NewMemoryBackend(10, 10)
	failing, _ := ratelimit.New(ratelimit.Config{Cache: memoryClient(t, brokenBackend{b}), Name: "f", Limit: 1, Window: time.Minute})
	failOpen, _ := ratelimit.New(ratelimit.Config{Cache: memoryClient(t, brokenBackend{b}), Name: "f", Limit: 1, Window: time.Minute,
		OnError: func(w http.ResponseWriter, r *http.Request, next http.Handler, _ error) { next.ServeHTTP(w, r) }})
	s := apptest.Settings()
	app := apptest.New(t, s, []cicadel.App{{Name: "api", Routes: []urls.Route{
		{Method: "GET", Path: "/me", Name: "api:me", Handler: limiter.Middleware(http.HandlerFunc(ok))},
		{Method: "GET", Path: "/closed", Name: "api:closed", Handler: failing.Middleware(http.HandlerFunc(ok))},
		{Method: "GET", Path: "/open", Name: "api:open", Handler: failOpen.Middleware(http.HandlerFunc(ok))},
	}}})
	client := apptest.NewClient(app)
	as := func(user string) *apptest.Response {
		return client.Request(t, "GET", "/me", nil, http.Header{"X-User": {user}})
	}
	if res := as("ana"); res.HTTP.StatusCode != 200 {
		t.Fatal(res.HTTP.StatusCode)
	}
	if res := as("ana"); res.HTTP.StatusCode != 429 || string(res.Body) != "slow down" || res.HTTP.Header.Get("Retry-After") == "" {
		t.Fatal("custom OnLimit", res.HTTP.StatusCode, string(res.Body))
	}
	if res := as("bo"); res.HTTP.StatusCode != 200 {
		t.Fatal("users share a limit", res.HTTP.StatusCode)
	}
	for range 3 {
		if res := client.Get(t, "/me"); res.HTTP.StatusCode != 200 {
			t.Fatal("skipped key was limited", res.HTTP.StatusCode)
		}
	}
	if res := client.Get(t, "/closed"); res.HTTP.StatusCode != 503 {
		t.Fatal("cache failure must fail closed by default", res.HTTP.StatusCode)
	}
	if res := client.Get(t, "/open"); res.HTTP.StatusCode != 200 {
		t.Fatal("OnError fail-open", res.HTTP.StatusCode)
	}
}

func TestConfigValidation(t *testing.T) {
	c := memoryClient(t, nil)
	for _, cfg := range []ratelimit.Config{
		{Name: "x", Limit: 1, Window: time.Second},
		{Cache: c, Limit: 1, Window: time.Second},
		{Cache: c, Name: "x", Window: time.Second},
		{Cache: c, Name: "x", Limit: 1, Window: time.Millisecond},
	} {
		if _, err := ratelimit.New(cfg); err == nil {
			t.Fatalf("accepted %+v", cfg)
		}
	}
	plain, _ := cache.NewMemoryBackend(10, 10)
	l, _ := ratelimit.New(ratelimit.Config{Cache: memoryClient(t, struct{ cache.Backend }{plain}), Name: "x", Limit: 1, Window: time.Second})
	if _, err := l.Allow(context.Background(), "k"); !errors.Is(err, cache.ErrCounterUnsupported) {
		t.Fatal(err)
	}
}

func BenchmarkRateLimit_Sliding(b *testing.B) {
	mb, _ := cache.NewMemoryBackend(10000, 64)
	reg, _ := cache.NewRegistry(map[string]cache.Alias{"limits": {Backend: mb, Namespace: "bench", Version: "1"}})
	client, _ := reg.Lookup("limits")
	lim, _ := ratelimit.New(ratelimit.Config{
		Cache:   client,
		Name:    "api",
		Limit:   1000000,
		Window:  time.Minute,
		Sliding: true,
	})
	h := lim.Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	req := httptest.NewRequest("GET", "/api", nil)
	req.RemoteAddr = "203.0.113.7:12345"
	b.ResetTimer()
	for range b.N {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
	}
}

type recordingCounter struct {
	*cache.MemoryBackend
	key string
}

func (b *recordingCounter) Increment(ctx context.Context, key string, delta int64, ttl time.Duration) (int64, error) {
	b.key = key
	return b.MemoryBackend.Increment(ctx, key, delta, ttl)
}

func TestCounterKeyFraming(t *testing.T) {
	mem, _ := cache.NewMemoryBackend(100, 64)
	backend := &recordingCounter{MemoryBackend: mem}
	client := memoryClient(t, backend)
	for _, tc := range []struct{ name, identity string }{
		{"a:b", "c"}, {"a", "b:c"}, {"a", ""}, {"a", strings.Repeat("client:", 512)},
		{strings.Repeat("scope:", 256), "user"},
	} {
		now := time.Unix(60, 0)
		l, err := ratelimit.New(ratelimit.Config{Cache: client, Name: tc.name, Limit: 1, Window: time.Minute, Sliding: true, Now: func() time.Time { return now }})
		if err != nil {
			t.Fatal(err)
		}
		for index := 1; index <= 2; index++ {
			res, err := l.Allow(t.Context(), tc.identity)
			if err != nil || res.Allowed != (index == 1) {
				t.Fatalf("window %d: %+v, %v", index, res, err)
			}
			// The custom backend sees only one digest, including the registry
			// namespace, version, alias, limiter name, identity and index.
			raw := fmt.Sprintf("4:test1:16:limitsratelimit:%d:%s:%d:%s:%d", len(tc.name), tc.name, len(tc.identity), tc.identity, index)
			want := fmt.Sprintf("cicadel:%x", sha256.Sum256([]byte(raw)))
			if backend.key != want {
				t.Fatalf("backend key %q, want %q", backend.key, want)
			}
			now = now.Add(time.Minute)
		}
	}
}

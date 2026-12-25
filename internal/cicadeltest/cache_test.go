package cicadeltest

import (
	"context"
	"github.com/cicadalabsmv/cicadel"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/cicadalabsmv/cicadel/pkg/cache"
	"github.com/cicadalabsmv/cicadel/pkg/cache/redis"
	"github.com/cicadalabsmv/cicadel/pkg/middleware/ratelimit"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

func TestDefaultCacheIsMemory(t *testing.T) {
	s := settings.Defaults()
	s.Debug = true
	a, err := cicadel.New(s, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := a.Cache().(*cache.MemoryBackend); !ok {
		t.Fatalf("default cache %T", a.Cache())
	}
	if err := a.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// Two application processes configured with the same CICADEL_CACHE_URL share
// one rate limit through Redis.
func TestRedisCacheURLSharesRateLimitAcrossApplications(t *testing.T) {
	server := miniredis.RunT(t)
	env := map[string]string{"CICADEL_DEBUG": "true", "CICADEL_CACHE_URL": "redis://" + server.Addr() + "/0?prefix=shop:"}
	s, err := settings.LoadWith(settings.Defaults(), func(k string) (string, bool) { v, ok := env[k]; return v, ok })
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(s.String(), server.Addr()) {
		t.Fatal("cache URL not redacted")
	}
	newApp := func() *cicadel.Application {
		var a *cicadel.Application
		limited := func(w http.ResponseWriter, r *http.Request) {
			registry, err := cache.NewRegistry(map[string]cache.Alias{"limits": {Backend: a.Cache(), Namespace: "shop", Version: "1"}})
			if err != nil {
				t.Fatal(err)
			}
			client, _ := registry.Lookup("limits")
			limiter, err := ratelimit.New(ratelimit.Config{Cache: client, Name: "login", Limit: 2, Window: time.Minute, Key: func(*http.Request) (string, bool) { return "user", true }})
			if err != nil {
				t.Fatal(err)
			}
			limiter.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })).ServeHTTP(w, r)
		}
		a, err := cicadel.New(s, []cicadel.App{{Name: "shop", Routes: []urls.Route{urls.Path("POST", "/login", "login", limited)}}})
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := a.Cache().(*redis.Backend); !ok {
			t.Fatalf("redis URL selected %T", a.Cache())
		}
		return a
	}
	first, second := newApp(), newApp()
	codes := []int{}
	for _, a := range []*cicadel.Application{first, second, first} {
		w := httptest.NewRecorder()
		a.ServeHTTP(w, httptest.NewRequest("POST", "http://localhost/login", nil))
		codes = append(codes, w.Code)
	}
	if codes[0] != 204 || codes[1] != 204 || codes[2] != http.StatusTooManyRequests {
		t.Fatalf("shared limit not enforced: %v", codes)
	}
	for _, k := range server.Keys() {
		if !strings.HasPrefix(k, "shop:") {
			t.Fatalf("unprefixed key %q", k)
		}
	}
	ctx := context.Background()
	if err := first.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(ctx); err != nil {
		t.Fatal("second close", err)
	}
	if _, _, err := first.Cache().Get(ctx, "k"); err == nil {
		t.Fatal("closed application still uses its redis pool")
	}
	if _, _, err := second.Cache().Get(ctx, "k"); err != nil {
		t.Fatal("closing one application closed another's pool", err)
	}
	_ = second.Close(ctx)
}

func TestCacheURLValidation(t *testing.T) {
	for _, raw := range []string{"memcached://host", "redis//host", "postgres://secret@host"} {
		env := map[string]string{"CICADEL_DEBUG": "true", "CICADEL_CACHE_URL": raw}
		_, err := settings.LoadWith(settings.Defaults(), func(k string) (string, bool) { v, ok := env[k]; return v, ok })
		if err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatalf("%q: %v", raw, err)
		}
	}
	s := settings.Defaults()
	s.Debug = true
	s.CacheURL = "redis://u:secret@host?bogus=1"
	if _, err := cicadel.New(s, nil); err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatal(err)
	}
}

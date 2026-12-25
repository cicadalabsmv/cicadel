package httpcache_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/a-h/templ"
	"github.com/cicadalabsmv/cicadel/pkg/cache"
	"github.com/cicadalabsmv/cicadel/pkg/cache/httpcache"
	"github.com/cicadalabsmv/cicadel/pkg/middleware/compress"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
)

func newTestClient(t *testing.T) *cache.Client {
	t.Helper()
	b, err := cache.NewMemoryBackend(1024, 2<<20)
	if err != nil {
		t.Fatal(err)
	}
	r, err := cache.NewRegistry(map[string]cache.Alias{
		"http": {Backend: b, Namespace: "test", Version: "v1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	c, err := r.Lookup("http")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestMiddlewareConfigValidation(t *testing.T) {
	c := newTestClient(t)

	if _, err := httpcache.Middleware(nil, httpcache.Config{TTL: time.Minute}); err == nil {
		t.Fatal("nil client accepted")
	}
	if _, err := httpcache.Middleware(c, httpcache.Config{TTL: 0}); !errors.Is(err, cache.ErrInvalidTTL) {
		t.Fatalf("zero TTL: %v", err)
	}
	if _, err := httpcache.Middleware(c, httpcache.Config{TTL: -time.Second}); !errors.Is(err, cache.ErrInvalidTTL) {
		t.Fatalf("negative TTL: %v", err)
	}
	if _, err := httpcache.Middleware(c, httpcache.Config{TTL: time.Minute, MaxBodyBytes: -1}); err == nil {
		t.Fatal("negative MaxBodyBytes accepted")
	}
	if _, err := httpcache.Middleware(c, httpcache.Config{TTL: time.Minute, AllowCookies: true}); err == nil {
		t.Fatal("AllowCookies without Key accepted")
	}
	for _, badVary := range []string{"", "*", "Bad Header", "X:Inject", "X\r\nEvil"} {
		if _, err := httpcache.Middleware(c, httpcache.Config{TTL: time.Minute, Vary: []string{badVary}}); err == nil {
			t.Fatalf("invalid Vary %q accepted", badVary)
		}
	}
	for _, badCopy := range []string{"", "*", "Set-Cookie", "set-cookie", "Cookie", "Authorization", "Bad Header"} {
		if _, err := httpcache.Middleware(c, httpcache.Config{TTL: time.Minute, CopyHeaders: []string{badCopy}}); err == nil {
			t.Fatalf("invalid CopyHeaders %q accepted", badCopy)
		}
	}
	for _, badStatus := range []int{0, 100, 199, 600} {
		if _, err := httpcache.Middleware(c, httpcache.Config{TTL: time.Minute, StatusCodes: []int{badStatus}}); err == nil {
			t.Fatalf("invalid StatusCode %d accepted", badStatus)
		}
	}
}

func TestMiddlewareGETHEADHeadersAndInvalidate(t *testing.T) {
	c := newTestClient(t)
	cfg := httpcache.Config{
		TTL:         30 * time.Second,
		Vary:        []string{"Accept-Language"},
		CopyHeaders: []string{"X-Custom"},
	}
	mw, err := httpcache.Middleware(c, cfg)
	if err != nil {
		t.Fatal(err)
	}

	var calls atomic.Int32
	h := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Language", r.Header.Get("Accept-Language"))
		w.Header().Set("ETag", `"v1"`)
		w.Header().Set("Last-Modified", "Mon, 01 Jan 2024 00:00:00 GMT")
		w.Header().Set("X-Custom", "kept")
		w.Header().Set("X-Internal-Secret", "not-replayed")
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			fmt.Fprintf(w, "render-%d-%s", n, r.Header.Get("Accept-Language"))
		}
	}))

	// First GET miss.
	req := httptest.NewRequest(http.MethodGet, "https://example.com/articles?page=1", nil)
	req.Header.Set("Accept-Language", "en")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "render-1-en" {
		t.Fatalf("miss: %d %q", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); got != "public, max-age=30" {
		t.Fatalf("Cache-Control = %q, want public, max-age=30", got)
	}
	if got := rec.Header().Get("Vary"); got != "Accept-Language" {
		t.Fatalf("Vary = %q", got)
	}

	// Second GET hit: handler not invoked, allowlisted headers preserved, internal header omitted.
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req)
	if calls.Load() != 1 {
		t.Fatalf("expected cache hit, handler calls = %d", calls.Load())
	}
	if rec2.Body.String() != "render-1-en" {
		t.Fatalf("hit body = %q", rec2.Body.String())
	}
	if rec2.Header().Get("Content-Type") != "text/html; charset=utf-8" ||
		rec2.Header().Get("Content-Language") != "en" ||
		rec2.Header().Get("ETag") != `"v1"` ||
		rec2.Header().Get("Last-Modified") != "Mon, 01 Jan 2024 00:00:00 GMT" ||
		rec2.Header().Get("Vary") != "Accept-Language" ||
		rec2.Header().Get("Cache-Control") != "public, max-age=30" ||
		rec2.Header().Get("X-Custom") != "kept" {
		t.Fatalf("preserved headers mismatch: %+v", rec2.Header())
	}
	if rec2.Header().Get("X-Internal-Secret") != "" {
		t.Fatalf("unconfigured header leaked on hit: %q", rec2.Header().Get("X-Internal-Secret"))
	}

	// Different Vary header value gets its own cache entry.
	reqFR := httptest.NewRequest(http.MethodGet, "https://example.com/articles?page=1", nil)
	reqFR.Header.Set("Accept-Language", "fr")
	recFR := httptest.NewRecorder()
	h.ServeHTTP(recFR, reqFR)
	if calls.Load() != 2 || recFR.Body.String() != "render-2-fr" {
		t.Fatalf("vary miss: calls=%d body=%q", calls.Load(), recFR.Body.String())
	}

	// HEAD is cached independently of GET and returns no body.
	reqHead := httptest.NewRequest(http.MethodHead, "https://example.com/articles?page=1", nil)
	reqHead.Header.Set("Accept-Language", "en")
	recHead := httptest.NewRecorder()
	h.ServeHTTP(recHead, reqHead)
	if calls.Load() != 3 || recHead.Body.Len() != 0 || recHead.Header().Get("ETag") != `"v1"` {
		t.Fatalf("HEAD miss: calls=%d body=%q headers=%+v", calls.Load(), recHead.Body.String(), recHead.Header())
	}
	recHead2 := httptest.NewRecorder()
	h.ServeHTTP(recHead2, reqHead)
	if calls.Load() != 3 || recHead2.Body.Len() != 0 || recHead2.Header().Get("ETag") != `"v1"` {
		t.Fatalf("HEAD hit: calls=%d body=%q", calls.Load(), recHead2.Body.String())
	}

	// Explicit Invalidate forces re-render for that exact key.
	key, err := httpcache.CacheKey(req, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := httpcache.Invalidate(context.Background(), c, key); err != nil {
		t.Fatal(err)
	}
	rec3 := httptest.NewRecorder()
	h.ServeHTTP(rec3, req)
	if calls.Load() != 4 || rec3.Body.String() != "render-4-en" {
		t.Fatalf("after Invalidate: calls=%d body=%q", calls.Load(), rec3.Body.String())
	}
	// French variant remains cached.
	recFR2 := httptest.NewRecorder()
	h.ServeHTTP(recFR2, reqFR)
	if calls.Load() != 4 || recFR2.Body.String() != "render-2-fr" {
		t.Fatalf("unrelated vary invalidated: calls=%d body=%q", calls.Load(), recFR2.Body.String())
	}
}

func TestMiddlewareSecurityInvariants(t *testing.T) {
	t.Run("NonGETHEADNotCached", func(t *testing.T) {
		c := newTestClient(t)
		mw, _ := httpcache.Middleware(c, httpcache.Config{TTL: time.Minute})
		var calls atomic.Int32
		h := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, "call-%d", calls.Add(1))
		}))
		for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions} {
			for range 2 {
				req := httptest.NewRequest(method, "/submit", nil)
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
			}
		}
		if calls.Load() != 10 {
			t.Fatalf("unsafe methods cached: calls=%d, want 10", calls.Load())
		}
	})

	t.Run("AuthorizationNeverCached", func(t *testing.T) {
		c := newTestClient(t)
		mw, _ := httpcache.Middleware(c, httpcache.Config{TTL: time.Minute})
		var calls atomic.Int32
		h := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, "user-%d-%s", calls.Add(1), r.Header.Get("Authorization"))
		}))
		// Prime anonymous cache first.
		anon := httptest.NewRequest(http.MethodGet, "/profile", nil)
		recAnon := httptest.NewRecorder()
		h.ServeHTTP(recAnon, anon)

		// Authenticated request must NOT read or write cache.
		authReq := httptest.NewRequest(http.MethodGet, "/profile", nil)
		authReq.Header.Set("Authorization", "Bearer secret-token")
		rec1 := httptest.NewRecorder()
		h.ServeHTTP(rec1, authReq)
		rec2 := httptest.NewRecorder()
		h.ServeHTTP(rec2, authReq)
		if rec1.Body.String() == recAnon.Body.String() || rec1.Body.String() == rec2.Body.String() {
			t.Fatalf("Authorization request cached or served anon: anon=%q auth1=%q auth2=%q",
				recAnon.Body.String(), rec1.Body.String(), rec2.Body.String())
		}
		if calls.Load() != 3 {
			t.Fatalf("calls = %d, want 3", calls.Load())
		}
	})

	t.Run("CookieNeverCachedByDefault", func(t *testing.T) {
		c := newTestClient(t)
		mw, _ := httpcache.Middleware(c, httpcache.Config{TTL: time.Minute})
		var calls atomic.Int32
		h := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, "resp-%d", calls.Add(1))
		}))
		// Prime anonymous cache first.
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/feed", nil))

		req := httptest.NewRequest(http.MethodGet, "/feed", nil)
		req.Header.Set("Cookie", "session=abc")
		rec1 := httptest.NewRecorder()
		h.ServeHTTP(rec1, req)
		rec2 := httptest.NewRecorder()
		h.ServeHTTP(rec2, req)
		if calls.Load() != 3 || rec1.Body.String() == rec2.Body.String() {
			t.Fatalf("cookied request cached: calls=%d r1=%q r2=%q", calls.Load(), rec1.Body.String(), rec2.Body.String())
		}
	})

	t.Run("AllowCookiesWithCustomKey", func(t *testing.T) {
		c := newTestClient(t)
		mw, err := httpcache.Middleware(c, httpcache.Config{
			TTL:          time.Minute,
			AllowCookies: true,
			Key: func(r *http.Request) (string, bool) {
				if _, err := r.Cookie("session"); err == nil {
					return "", false // bypass logged-in users
				}
				locale := "en"
				if ck, err := r.Cookie("locale"); err == nil {
					locale = ck.Value
				}
				return "page:" + r.URL.Path + ":" + locale, true
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		var calls atomic.Int32
		h := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, "v-%d", calls.Add(1))
		}))

		// Safe locale cookie IS cached per locale.
		reqEN := httptest.NewRequest(http.MethodGet, "/home", nil)
		reqEN.AddCookie(&http.Cookie{Name: "locale", Value: "en"})
		rec1 := httptest.NewRecorder()
		h.ServeHTTP(rec1, reqEN)
		rec2 := httptest.NewRecorder()
		h.ServeHTTP(rec2, reqEN)
		if calls.Load() != 1 || rec1.Body.String() != rec2.Body.String() {
			t.Fatalf("AllowCookies locale cache failed: calls=%d", calls.Load())
		}

		// Session cookie returns ok=false from custom Key -> bypasses cache.
		reqSess := httptest.NewRequest(http.MethodGet, "/home", nil)
		reqSess.AddCookie(&http.Cookie{Name: "session", Value: "secret"})
		h.ServeHTTP(httptest.NewRecorder(), reqSess)
		h.ServeHTTP(httptest.NewRecorder(), reqSess)
		if calls.Load() != 3 {
			t.Fatalf("session bypass failed: calls=%d, want 3", calls.Load())
		}
	})

	t.Run("RequestCacheControlNoStore", func(t *testing.T) {
		c := newTestClient(t)
		mw, _ := httpcache.Middleware(c, httpcache.Config{TTL: time.Minute})
		var calls atomic.Int32
		h := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, "call-%d", calls.Add(1))
		}))

		req := httptest.NewRequest(http.MethodGet, "/data", nil)
		req.Header.Set("Cache-Control", "max-age=0, NO-STORE")
		h.ServeHTTP(httptest.NewRecorder(), req)
		h.ServeHTTP(httptest.NewRecorder(), req)
		if calls.Load() != 2 {
			t.Fatalf("request no-store cached: calls=%d", calls.Load())
		}
	})

	t.Run("ResponseSetCookiePrivateNoStoreVaryStarStatus", func(t *testing.T) {
		cases := []struct {
			name   string
			handle func(w http.ResponseWriter, n int32)
		}{
			{
				name: "Set-Cookie",
				handle: func(w http.ResponseWriter, n int32) {
					http.SetCookie(w, &http.Cookie{Name: "sid", Value: "secret"})
					fmt.Fprintf(w, "sc-%d", n)
				},
			},
			{
				name: "Cache-Control private",
				handle: func(w http.ResponseWriter, n int32) {
					w.Header().Set("Cache-Control", "private, max-age=60")
					fmt.Fprintf(w, "priv-%d", n)
				},
			},
			{
				name: "Cache-Control private with field",
				handle: func(w http.ResponseWriter, n int32) {
					w.Header().Set("Cache-Control", `public, private="X-User"`)
					fmt.Fprintf(w, "privf-%d", n)
				},
			},
			{
				name: "Cache-Control no-store",
				handle: func(w http.ResponseWriter, n int32) {
					w.Header().Set("Cache-Control", "NO-STORE")
					fmt.Fprintf(w, "ns-%d", n)
				},
			},
			{
				name: "Vary star",
				handle: func(w http.ResponseWriter, n int32) {
					w.Header().Set("Vary", "Accept-Encoding, *")
					fmt.Fprintf(w, "vs-%d", n)
				},
			},
			{
				name: "Disallowed status 404",
				handle: func(w http.ResponseWriter, n int32) {
					w.WriteHeader(http.StatusNotFound)
					fmt.Fprintf(w, "nf-%d", n)
				},
			},
			{
				name: "Disallowed status 500",
				handle: func(w http.ResponseWriter, n int32) {
					w.WriteHeader(http.StatusInternalServerError)
					fmt.Fprintf(w, "err-%d", n)
				},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				c := newTestClient(t)
				mw, _ := httpcache.Middleware(c, httpcache.Config{TTL: time.Minute})
				var calls atomic.Int32
				h := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					tc.handle(w, calls.Add(1))
				}))

				rec1 := httptest.NewRecorder()
				h.ServeHTTP(rec1, httptest.NewRequest(http.MethodGet, "/test", nil))
				rec2 := httptest.NewRecorder()
				h.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/test", nil))
				if calls.Load() != 2 || rec1.Body.String() == rec2.Body.String() {
					t.Fatalf("%s was cached: calls=%d b1=%q b2=%q", tc.name, calls.Load(), rec1.Body.String(), rec2.Body.String())
				}
				// Must not inject public Cache-Control on uncacheable responses.
				if strings.Contains(rec1.Header().Get("Cache-Control"), "public, max-age=60") && tc.name != "Cache-Control private with field" {
					t.Fatalf("%s received injected public Cache-Control: %q", tc.name, rec1.Header().Get("Cache-Control"))
				}
			})
		}
	})
}

func TestMiddlewareOversizedBodyStreamsThrough(t *testing.T) {
	c := newTestClient(t)
	mw, err := httpcache.Middleware(c, httpcache.Config{
		TTL:          time.Minute,
		MaxBodyBytes: 16,
	})
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	payload := strings.Repeat("A", 10) + strings.Repeat("B", 10) // 20 bytes > 16
	h := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, payload[:10])
		_, _ = io.WriteString(w, payload[10:])
	}))

	rec1 := httptest.NewRecorder()
	h.ServeHTTP(rec1, httptest.NewRequest(http.MethodGet, "/big", nil))
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/big", nil))
	if calls.Load() != 2 {
		t.Fatalf("oversized response cached: calls=%d, want 2", calls.Load())
	}
	if rec1.Body.String() != payload || rec2.Body.String() != payload {
		t.Fatalf("streamed body corrupted: %q vs %q", rec1.Body.String(), rec2.Body.String())
	}
	if rec1.Header().Get("Cache-Control") != "" {
		t.Fatalf("oversized response got Cache-Control: %q", rec1.Header().Get("Cache-Control"))
	}
}

func TestMiddlewareIncludeHostAndCustomCacheControl(t *testing.T) {
	c := newTestClient(t)
	mw, err := httpcache.Middleware(c, httpcache.Config{
		TTL:         time.Minute,
		IncludeHost: true,
		StatusCodes: []int{http.StatusOK, http.StatusMovedPermanently},
	})
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	h := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		w.Header().Set("Cache-Control", "public, max-age=120, immutable")
		fmt.Fprintf(w, "%s-%d", r.Host, n)
	}))

	reqA := httptest.NewRequest(http.MethodGet, "https://TenantA.example/p", nil)
	reqB := httptest.NewRequest(http.MethodGet, "https://tenantb.example/p", nil)
	reqALower := httptest.NewRequest(http.MethodGet, "https://tenanta.example/p", nil)

	recA := httptest.NewRecorder()
	h.ServeHTTP(recA, reqA)
	recB := httptest.NewRecorder()
	h.ServeHTTP(recB, reqB)
	recALower := httptest.NewRecorder()
	h.ServeHTTP(recALower, reqALower)

	if calls.Load() != 2 {
		t.Fatalf("host scoping failed: calls=%d, want 2", calls.Load())
	}
	if recA.Body.String() != "TenantA.example-1" || recALower.Body.String() != "TenantA.example-1" {
		t.Fatalf("case-insensitive host hit mismatch: %q vs %q", recA.Body.String(), recALower.Body.String())
	}
	if recB.Body.String() != "tenantb.example-2" {
		t.Fatalf("tenant B leaked tenant A: %q", recB.Body.String())
	}
	if recALower.Header().Get("Cache-Control") != "public, max-age=120, immutable" {
		t.Fatalf("handler Cache-Control overwritten: %q", recALower.Header().Get("Cache-Control"))
	}
}

type failingBackend struct{ err error }

func (f failingBackend) Get(context.Context, string) ([]byte, bool, error) {
	return nil, false, f.err
}
func (f failingBackend) Set(context.Context, string, []byte, time.Duration) error { return f.err }
func (f failingBackend) Delete(context.Context, string) error                     { return f.err }

func TestMiddlewareFailOpenOnBackendErrorAndCorruptData(t *testing.T) {
	backendErr := errors.New("redis unreachable")
	r, _ := cache.NewRegistry(map[string]cache.Alias{
		"broken": {Backend: failingBackend{backendErr}, Namespace: "test", Version: "1"},
	})
	brokenClient, _ := r.Lookup("broken")

	var reported atomic.Int32
	mw, err := httpcache.Middleware(brokenClient, httpcache.Config{
		TTL: time.Minute,
		OnError: func(_ *http.Request, err error) {
			if errors.Is(err, backendErr) {
				reported.Add(1)
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	h := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "live-response")
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ok", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "live-response" {
		t.Fatalf("fail-open failed: %d %q", rec.Code, rec.Body.String())
	}
	if reported.Load() != 1 {
		t.Fatalf("OnError calls = %d, want 1", reported.Load())
	}

	// Corrupt bytes in cache must also fail open cleanly.
	c := newTestClient(t)
	cfg := httpcache.Config{TTL: time.Minute}
	var corruptReported atomic.Int32
	cfg.OnError = func(_ *http.Request, _ error) { corruptReported.Add(1) }
	mw2, _ := httpcache.Middleware(c, cfg)
	req := httptest.NewRequest(http.MethodGet, "/corrupt", nil)
	key, _ := httpcache.CacheKey(req, cfg)
	if err := c.Set(context.Background(), key, []byte("not-a-valid-entry"), time.Minute); err != nil {
		t.Fatal(err)
	}
	h2 := mw2(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "recovered")
	}))
	rec2 := httptest.NewRecorder()
	h2.ServeHTTP(rec2, req)
	if rec2.Code != http.StatusOK || rec2.Body.String() != "recovered" || corruptReported.Load() != 1 {
		t.Fatalf("corrupt cache recovery: code=%d body=%q errs=%d", rec2.Code, rec2.Body.String(), corruptReported.Load())
	}
}

func TestMiddlewareConcurrency(t *testing.T) {
	c := newTestClient(t)
	mw, err := httpcache.Middleware(c, httpcache.Config{
		TTL:  time.Minute,
		Vary: []string{"Accept-Language"},
	})
	if err != nil {
		t.Fatal(err)
	}
	h := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprintf(w, "path=%s lang=%s", r.URL.Path, r.Header.Get("Accept-Language"))
	}))

	var wg sync.WaitGroup
	for i := range 24 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			lang := "en"
			if id%2 == 1 {
				lang = "ar"
			}
			for j := range 25 {
				req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/item/%d", j%4), nil)
				req.Header.Set("Accept-Language", lang)
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				want := fmt.Sprintf("path=/item/%d lang=%s", j%4, lang)
				if rec.Code != http.StatusOK || rec.Body.String() != want {
					t.Errorf("got (%d, %q), want (200, %q)", rec.Code, rec.Body.String(), want)
				}
			}
		}(i)
	}
	wg.Wait()
}

func TestFragmentCachingAndEscaping(t *testing.T) {
	c := newTestClient(t)
	ctx := context.Background()

	var renders atomic.Int32
	render := func(ctx context.Context) (ui.Content, error) {
		n := renders.Add(1)
		return ui.Group(
			ui.Fragment(templ.ComponentFunc(func(ctx context.Context, w io.Writer) error {
				_, err := fmt.Fprintf(w, "<div data-render=\"%d\">", n)
				return err
			})),
			ui.Text("<script>alert(1)</script>"),
			ui.Fragment(templ.ComponentFunc(func(ctx context.Context, w io.Writer) error {
				_, err := io.WriteString(w, "</div>")
				return err
			})),
		), nil
	}

	// Miss renders and stores escaped HTML.
	frag1, err := httpcache.Fragment(ctx, c, "sidebar:public:en", time.Minute, render)
	if err != nil {
		t.Fatalf("Fragment miss: %v", err)
	}
	var out1 bytes.Buffer
	if err := frag1.Render(ctx, &out1); err != nil {
		t.Fatalf("Render miss: %v", err)
	}
	want := `<div data-render="1">&lt;script&gt;alert(1)&lt;/script&gt;</div>`
	if out1.String() != want {
		t.Fatalf("miss output = %q, want %q", out1.String(), want)
	}

	// Hit skips render and produces identical escaped HTML (no double-escaping, no raw XSS).
	frag2, err := httpcache.Fragment(ctx, c, "sidebar:public:en", time.Minute, render)
	if err != nil {
		t.Fatalf("Fragment hit: %v", err)
	}
	var out2 bytes.Buffer
	if err := frag2.Render(ctx, &out2); err != nil {
		t.Fatalf("Render hit: %v", err)
	}
	if renders.Load() != 1 || out2.String() != want {
		t.Fatalf("hit: renders=%d out=%q", renders.Load(), out2.String())
	}

	// Invalidate forces re-render.
	if err := httpcache.Invalidate(ctx, c, "sidebar:public:en"); err != nil {
		t.Fatal(err)
	}
	frag3, err := httpcache.Fragment(ctx, c, "sidebar:public:en", time.Minute, render)
	if err != nil {
		t.Fatalf("Fragment after invalidate: %v", err)
	}
	var out3 bytes.Buffer
	if err := frag3.Render(ctx, &out3); err != nil {
		t.Fatal(err)
	}
	if renders.Load() != 2 || !strings.Contains(out3.String(), `data-render="2"`) {
		t.Fatalf("after invalidate: renders=%d out=%q", renders.Load(), out3.String())
	}

	// Render error is propagated without populating cache.
	renderErr := errors.New("db failed")
	if _, err := httpcache.Fragment(ctx, c, "err-key", time.Minute, func(context.Context) (ui.Content, error) {
		return ui.Content{}, renderErr
	}); !errors.Is(err, renderErr) {
		t.Fatalf("render error: %v", err)
	}
	if _, ok, _ := c.Get(ctx, "err-key"); ok {
		t.Fatal("failed render populated cache")
	}

	// Validation errors.
	if _, err := httpcache.Fragment(ctx, nil, "k", time.Minute, render); err == nil {
		t.Fatal("nil client accepted")
	}
	if _, err := httpcache.Fragment(ctx, c, "k", 0, render); !errors.Is(err, cache.ErrInvalidTTL) {
		t.Fatalf("invalid TTL: %v", err)
	}
	if _, err := httpcache.Fragment(ctx, c, "k", time.Minute, nil); err == nil {
		t.Fatal("nil render accepted")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := httpcache.Fragment(canceled, c, "k", time.Minute, render); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled ctx: %v", err)
	}
}

func TestCacheKeyFramingAmbiguity(t *testing.T) {
	cfg := httpcache.Config{
		TTL:         time.Minute,
		IncludeHost: true,
		Vary:        []string{"Accept-Language", "Accept-Encoding"},
	}

	req1 := &http.Request{
		Method: http.MethodGet,
		Host:   "example.com",
		URL:    &url.URL{Path: "/a", RawQuery: "b"},
		Header: http.Header{"Accept-Language": {"en"}, "Accept-Encoding": {"gzip"}},
	}
	req2 := &http.Request{
		Method: http.MethodGet,
		Host:   "example.com",
		URL:    &url.URL{Path: "/a?b", RawQuery: ""},
		Header: http.Header{"Accept-Language": {"en"}, "Accept-Encoding": {"gzip"}},
	}
	k1, err := httpcache.CacheKey(req1, cfg)
	if err != nil {
		t.Fatal(err)
	}
	k2, err := httpcache.CacheKey(req2, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if k1 == k2 {
		t.Fatal("path/query framing collision")
	}

	// Vary header order in Config must not change key.
	cfgReordered := httpcache.Config{
		TTL:         time.Minute,
		IncludeHost: true,
		Vary:        []string{"accept-encoding", "ACCEPT-LANGUAGE"},
	}
	k1Reordered, err := httpcache.CacheKey(req1, cfgReordered)
	if err != nil {
		t.Fatal(err)
	}
	if k1 != k1Reordered {
		t.Fatalf("Vary order/case changed key: %q vs %q", k1, k1Reordered)
	}

	// Missing header vs empty header value must differ.
	reqMissing := &http.Request{Method: http.MethodGet, Host: "example.com", URL: &url.URL{Path: "/a"}, Header: http.Header{}}
	reqEmpty := &http.Request{Method: http.MethodGet, Host: "example.com", URL: &url.URL{Path: "/a"}, Header: http.Header{"Accept-Language": {""}}}
	km, _ := httpcache.CacheKey(reqMissing, cfg)
	ke, _ := httpcache.CacheKey(reqEmpty, cfg)
	if km == ke {
		t.Fatal("missing Vary header collided with empty Vary header")
	}
}

func gunzipBody(t *testing.T, data []byte) string {
	t.Helper()
	gr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	defer gr.Close()
	out, err := io.ReadAll(gr)
	if err != nil {
		t.Fatalf("gunzip read: %v", err)
	}
	return string(out)
}

func TestMiddlewareContentEncodingWithVaryAcceptEncoding(t *testing.T) {
	c := newTestClient(t)
	cacheMW, err := httpcache.Middleware(c, httpcache.Config{
		TTL:  time.Minute,
		Vary: []string{"accept-encoding"}, // lowercase to verify canonicalization
	})
	if err != nil {
		t.Fatal(err)
	}
	gzipMW, err := compress.Gzip(compress.Config{MinBytes: 1})
	if err != nil {
		t.Fatal(err)
	}

	var calls atomic.Int32
	payload := strings.Repeat("compressible-article-body-", 16)
	h := cacheMW(gzipMW(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		fmt.Fprintf(w, "render-%d:%s", n, payload)
	})))

	// 1. Gzip request miss: Content-Encoding: gzip preserved and decompresses cleanly.
	reqGzip := httptest.NewRequest(http.MethodGet, "/compressed", nil)
	reqGzip.Header.Set("Accept-Encoding", "gzip")
	recMiss := httptest.NewRecorder()
	h.ServeHTTP(recMiss, reqGzip)
	if recMiss.Code != http.StatusOK || calls.Load() != 1 {
		t.Fatalf("gzip miss: code=%d calls=%d", recMiss.Code, calls.Load())
	}
	if got := recMiss.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("gzip miss Content-Encoding = %q, want gzip", got)
	}
	if got := gunzipBody(t, recMiss.Body.Bytes()); got != "render-1:"+payload {
		t.Fatalf("gzip miss decompressed = %q", got)
	}

	// 2. Gzip request hit: Content-Encoding: gzip STILL preserved and decompresses cleanly.
	recHit := httptest.NewRecorder()
	h.ServeHTTP(recHit, reqGzip)
	if recHit.Code != http.StatusOK || calls.Load() != 1 {
		t.Fatalf("gzip hit: code=%d calls=%d", recHit.Code, calls.Load())
	}
	if got := recHit.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("gzip hit Content-Encoding = %q, want gzip", got)
	}
	if got := gunzipBody(t, recHit.Body.Bytes()); got != "render-1:"+payload {
		t.Fatalf("gzip hit decompressed = %q", got)
	}

	// 3. Request without Accept-Encoding must NOT receive gzipped bytes.
	reqPlain := httptest.NewRequest(http.MethodGet, "/compressed", nil)
	recPlain := httptest.NewRecorder()
	h.ServeHTTP(recPlain, reqPlain)
	if recPlain.Code != http.StatusOK || calls.Load() != 2 {
		t.Fatalf("plain miss: code=%d calls=%d", recPlain.Code, calls.Load())
	}
	if got := recPlain.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("plain miss Content-Encoding = %q, want empty", got)
	}
	if got := recPlain.Body.String(); got != "render-2:"+payload {
		t.Fatalf("plain miss body = %q", got)
	}

	// 4. Second plain request hits plain cache entry without gzip bytes.
	recPlainHit := httptest.NewRecorder()
	h.ServeHTTP(recPlainHit, reqPlain)
	if recPlainHit.Code != http.StatusOK || calls.Load() != 2 {
		t.Fatalf("plain hit: code=%d calls=%d", recPlainHit.Code, calls.Load())
	}
	if got := recPlainHit.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("plain hit Content-Encoding = %q, want empty", got)
	}
	if got := recPlainHit.Body.String(); got != "render-2:"+payload {
		t.Fatalf("plain hit body = %q", got)
	}
}

func TestMiddlewareContentEncodingWithoutVaryAcceptEncodingNotCached(t *testing.T) {
	t.Run("ExplicitGzipHandler", func(t *testing.T) {
		c := newTestClient(t)
		cacheMW, err := httpcache.Middleware(c, httpcache.Config{
			TTL:  time.Minute,
			Vary: []string{"Accept-Language"}, // Accept-Encoding intentionally omitted
		})
		if err != nil {
			t.Fatal(err)
		}

		var calls atomic.Int32
		h := cacheMW(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := calls.Add(1)
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.Header().Set("Content-Encoding", "gzip")
			var buf bytes.Buffer
			gw := gzip.NewWriter(&buf)
			_, _ = fmt.Fprintf(gw, "compressed-%d", n)
			_ = gw.Close()
			_, _ = w.Write(buf.Bytes())
		}))

		req1 := httptest.NewRequest(http.MethodGet, "/encoded", nil)
		rec1 := httptest.NewRecorder()
		h.ServeHTTP(rec1, req1)
		if rec1.Code != http.StatusOK || calls.Load() != 1 {
			t.Fatalf("first request: code=%d calls=%d", rec1.Code, calls.Load())
		}
		if got := rec1.Header().Get("Content-Encoding"); got != "gzip" {
			t.Fatalf("first request Content-Encoding = %q, want gzip", got)
		}
		if got := gunzipBody(t, rec1.Body.Bytes()); got != "compressed-1" {
			t.Fatalf("first request body = %q", got)
		}
		if got := rec1.Header().Get("Cache-Control"); got != "" {
			t.Fatalf("uncacheable encoded response got Cache-Control = %q", got)
		}

		// Subsequent request must remain a cache miss.
		req2 := httptest.NewRequest(http.MethodGet, "/encoded", nil)
		rec2 := httptest.NewRecorder()
		h.ServeHTTP(rec2, req2)
		if rec2.Code != http.StatusOK || calls.Load() != 2 {
			t.Fatalf("second request cached compressed response: code=%d calls=%d", rec2.Code, calls.Load())
		}
		if got := gunzipBody(t, rec2.Body.Bytes()); got != "compressed-2" {
			t.Fatalf("second request body = %q", got)
		}
	})

	t.Run("WrappedCompressGzipDoesNotLeakToPlainClient", func(t *testing.T) {
		c := newTestClient(t)
		cacheMW, err := httpcache.Middleware(c, httpcache.Config{
			TTL: time.Minute,
		})
		if err != nil {
			t.Fatal(err)
		}
		gzipMW, err := compress.Gzip(compress.Config{MinBytes: 1})
		if err != nil {
			t.Fatal(err)
		}

		var calls atomic.Int32
		payload := strings.Repeat("hello-world-", 20)
		h := cacheMW(gzipMW(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := calls.Add(1)
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			fmt.Fprintf(w, "call-%d:%s", n, payload)
		})))

		// Gzip request is served compressed but must NOT be stored in cache.
		reqGzip := httptest.NewRequest(http.MethodGet, "/page", nil)
		reqGzip.Header.Set("Accept-Encoding", "gzip")
		rec1 := httptest.NewRecorder()
		h.ServeHTTP(rec1, reqGzip)
		if rec1.Header().Get("Content-Encoding") != "gzip" || calls.Load() != 1 {
			t.Fatalf("gzip 1: enc=%q calls=%d", rec1.Header().Get("Content-Encoding"), calls.Load())
		}
		if got := gunzipBody(t, rec1.Body.Bytes()); got != "call-1:"+payload {
			t.Fatalf("gzip 1 body = %q", got)
		}

		// Second gzip request must still miss.
		rec2 := httptest.NewRecorder()
		h.ServeHTTP(rec2, reqGzip)
		if calls.Load() != 2 || gunzipBody(t, rec2.Body.Bytes()) != "call-2:"+payload {
			t.Fatalf("gzip 2: calls=%d", calls.Load())
		}

		// Plain request must receive plain uncompressed bytes, never cached gzip bytes.
		reqPlain := httptest.NewRequest(http.MethodGet, "/page", nil)
		recPlain := httptest.NewRecorder()
		h.ServeHTTP(recPlain, reqPlain)
		if calls.Load() != 3 || recPlain.Header().Get("Content-Encoding") != "" || recPlain.Body.String() != "call-3:"+payload {
			t.Fatalf("plain request: calls=%d enc=%q body=%q", calls.Load(), recPlain.Header().Get("Content-Encoding"), recPlain.Body.String())
		}
	})
}

func FuzzCacheKey(f *testing.F) {
	f.Add("GET", "example.com", "/articles/1", "page=1&sort=asc", "en-US", "gzip", true)
	f.Add("HEAD", "EXAMPLE.COM:8080", "/a:b;c", "x=1:2;3", "fr, en;q=0.8", "", false)
	f.Add("GET", "", "/", "", "", "", false)
	f.Add("GET", "h", strings.Repeat("/seg", 400), strings.Repeat("k=v&", 400), strings.Repeat("x", 2000), "br", true)

	f.Fuzz(func(t *testing.T, method, host, path, rawQuery, lang, enc string, includeHost bool) {
		cfg := httpcache.Config{
			TTL:         time.Minute,
			IncludeHost: includeHost,
			Vary:        []string{"Accept-Language", "Accept-Encoding"},
		}
		h := http.Header{}
		if lang != "" {
			h.Add("Accept-Language", lang)
		}
		if enc != "" {
			h.Add("Accept-Encoding", enc)
		}
		req := &http.Request{
			Method: method,
			Host:   host,
			URL:    &url.URL{Path: path, RawQuery: rawQuery},
			Header: h,
		}
		k1, err := httpcache.CacheKey(req, cfg)
		if err != nil {
			t.Fatalf("CacheKey failed: %v", err)
		}
		if len(k1) == 0 || len(k1) > 1024 {
			t.Fatalf("CacheKey length out of bounds: %d", len(k1))
		}
		k2, err := httpcache.CacheKey(req, cfg)
		if err != nil || k1 != k2 {
			t.Fatalf("CacheKey non-deterministic: %q vs %q (%v)", k1, k2, err)
		}
		// Distinct path must not collide with same query.
		reqDiff := &http.Request{
			Method: method,
			Host:   host,
			URL:    &url.URL{Path: path + "/extra", RawQuery: rawQuery},
			Header: h,
		}
		kDiff, err := httpcache.CacheKey(reqDiff, cfg)
		if err != nil {
			t.Fatalf("CacheKey diff failed: %v", err)
		}
		if k1 == kDiff {
			t.Fatalf("CacheKey collision for distinct paths %q and %q", path, path+"/extra")
		}
	})
}

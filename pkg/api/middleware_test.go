package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/response"
)

func TestBoundaryNormalizesRouterAndMiddlewareFailures(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /items", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	mux.HandleFunc("GET /panic", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("secret partial response"))
		panic("secret panic")
	})
	mux.HandleFunc("GET /limited", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "12")
		w.Header().Set("Content-Length", "21")
		http.Error(w, "internal limit detail", http.StatusTooManyRequests)
	})
	for _, tc := range []struct {
		method, path string
		status       int
		code, header string
	}{
		{"GET", "/missing", 404, "not_found", ""},
		{"POST", "/items", 405, "method_not_allowed", "Allow"},
		{"GET", "/panic", 500, "internal_error", ""},
		{"GET", "/limited", 429, "rate_limited", "Retry-After"},
	} {
		w := httptest.NewRecorder()
		Boundary(mux).ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
		if w.Code != tc.status || !strings.Contains(w.Body.String(), `"code":"`+tc.code+`"`) || strings.Contains(w.Body.String(), "secret") || strings.Contains(w.Body.String(), "internal limit detail") {
			t.Errorf("%s %s: %d %s", tc.method, tc.path, w.Code, w.Body.String())
		}
		if tc.header != "" && w.Header().Get(tc.header) == "" {
			t.Errorf("missing %s", tc.header)
		}
		if w.Header().Get("Content-Length") != "" {
			t.Errorf("stale Content-Length on %s", tc.path)
		}
	}
}

func TestBoundaryPreservesOuterVaryAndSetCookie(t *testing.T) {
	outerMW := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			response.AddVary(w, "Origin")
			response.AddVary(w, "Cookie")
			http.SetCookie(w, &http.Cookie{Name: "session", Value: "outer-sess", Path: "/"})
			w.Header().Set("X-Replace-Me", "outer")
			next.ServeHTTP(w, r)
		})
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /ok", func(w http.ResponseWriter, r *http.Request) {
		response.AddVary(w, "Accept", "HX-Request", "Cookie")
		http.SetCookie(w, &http.Cookie{Name: "prefs", Value: "inner-prefs", Path: "/"})
		w.Header().Set("X-Replace-Me", "inner")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	mux.HandleFunc("GET /err", func(w http.ResponseWriter, r *http.Request) {
		response.AddVary(w, "Accept")
		http.SetCookie(w, &http.Cookie{Name: "err_cookie", Value: "inner-err", Path: "/"})
		w.Header().Set("X-Replace-Me", "inner-err")
		_ = Fail(w, http.StatusForbidden, "forbidden", "Access denied", nil)
	})

	handler := outerMW(Boundary(mux))

	t.Run("SuccessMergesVaryAndAppendsSetCookie", func(t *testing.T) {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ok", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		gotVary := splitHeaderTokens(rec.Header().Values("Vary"))
		wantVary := []string{"Origin", "Cookie", "Accept", "Hx-Request"}
		if !slices.Equal(gotVary, wantVary) {
			t.Fatalf("Vary tokens = %v, want %v (raw=%v)", gotVary, wantVary, rec.Header().Values("Vary"))
		}
		cookies := rec.Header().Values("Set-Cookie")
		if len(cookies) != 2 || !strings.Contains(cookies[0], "session=outer-sess") || !strings.Contains(cookies[1], "prefs=inner-prefs") {
			t.Fatalf("Set-Cookie = %v, want outer session + inner prefs", cookies)
		}
		if got := rec.Header().Get("X-Replace-Me"); got != "inner" {
			t.Fatalf("X-Replace-Me = %q, want inner", got)
		}
	})

	t.Run("ErrorPreservesOuterAndInnerVaryAndSetCookie", func(t *testing.T) {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/err", nil))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", rec.Code)
		}
		gotVary := splitHeaderTokens(rec.Header().Values("Vary"))
		wantVary := []string{"Origin", "Cookie", "Accept"}
		if !slices.Equal(gotVary, wantVary) {
			t.Fatalf("Vary tokens = %v, want %v (raw=%v)", gotVary, wantVary, rec.Header().Values("Vary"))
		}
		cookies := rec.Header().Values("Set-Cookie")
		if len(cookies) != 2 || !strings.Contains(cookies[0], "session=outer-sess") || !strings.Contains(cookies[1], "err_cookie=inner-err") {
			t.Fatalf("Set-Cookie = %v, want outer session + inner err_cookie", cookies)
		}
		if got := rec.Header().Get("X-Replace-Me"); got != "inner-err" {
			t.Fatalf("X-Replace-Me = %q, want inner-err", got)
		}
	})
}

func splitHeaderTokens(values []string) []string {
	var out []string
	for _, v := range values {
		for _, part := range strings.Split(v, ",") {
			if tok := strings.TrimSpace(part); tok != "" {
				out = append(out, tok)
			}
		}
	}
	return out
}

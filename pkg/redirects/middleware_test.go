package redirects

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/response"
)

func splitVaryTokens(vals []string) []string {
	var out []string
	for _, v := range vals {
		for _, part := range strings.Split(v, ",") {
			if tok := strings.TrimSpace(part); tok != "" {
				out = append(out, tok)
			}
		}
	}
	return out
}

func TestMiddlewareUnitPreservesOuterVaryAndSetCookie(t *testing.T) {
	svc := &Service{}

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
		http.SetCookie(w, &http.Cookie{Name: "csrf", Value: "inner-csrf", Path: "/"})
		w.Header().Set("X-Replace-Me", "inner")
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("GET /empty", func(w http.ResponseWriter, r *http.Request) {
		response.AddVary(w, "HX-Request")
		http.SetCookie(w, &http.Cookie{Name: "silent", Value: "1", Path: "/"})
		w.Header().Set("X-Replace-Me", "inner-empty")
	})

	handler := outerMW(svc.Middleware(mux))

	t.Run("Passthrough200", func(t *testing.T) {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ok", nil))
		if rec.Code != http.StatusOK || rec.Body.String() != "ok" {
			t.Fatalf("got %d %q", rec.Code, rec.Body.String())
		}
		wantVary := []string{"Origin", "Cookie", "Accept", "Hx-Request"}
		if got := splitVaryTokens(rec.Header().Values("Vary")); !slices.Equal(got, wantVary) {
			t.Fatalf("Vary = %v, want %v", got, wantVary)
		}
		cookies := rec.Header().Values("Set-Cookie")
		if len(cookies) != 2 || !strings.Contains(cookies[0], "session=outer-sess") || !strings.Contains(cookies[1], "csrf=inner-csrf") {
			t.Fatalf("Set-Cookie = %v, want outer session + inner csrf", cookies)
		}
		if got := rec.Header().Get("X-Replace-Me"); got != "inner" {
			t.Fatalf("X-Replace-Me = %q, want inner", got)
		}
	})

	t.Run("NoWriteHandler", func(t *testing.T) {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/empty", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("got %d, want 200", rec.Code)
		}
		wantVary := []string{"Origin", "Cookie", "Hx-Request"}
		if got := splitVaryTokens(rec.Header().Values("Vary")); !slices.Equal(got, wantVary) {
			t.Fatalf("Vary = %v, want %v", got, wantVary)
		}
		cookies := rec.Header().Values("Set-Cookie")
		if len(cookies) != 2 || !strings.Contains(cookies[0], "session=outer-sess") || !strings.Contains(cookies[1], "silent=1") {
			t.Fatalf("Set-Cookie = %v, want outer session + inner silent", cookies)
		}
		if got := rec.Header().Get("X-Replace-Me"); got != "inner-empty" {
			t.Fatalf("X-Replace-Me = %q, want inner-empty", got)
		}
	})

	t.Run("Replay404", func(t *testing.T) {
		rec := httptest.NewRecorder()
		response.AddVary(rec, "Origin", "Cookie")
		http.SetCookie(rec, &http.Cookie{Name: "session", Value: "outer-sess", Path: "/"})
		rec.Header().Set("X-Replace-Me", "outer")

		iw := &notFoundInterceptor{
			ResponseWriter: rec,
			hdr:            make(http.Header, 4),
		}
		response.AddVary(iw, "Accept", "Cookie")
		http.SetCookie(iw, &http.Cookie{Name: "flash", Value: "missing", Path: "/"})
		iw.Header().Set("X-Replace-Me", "inner-404")
		iw.WriteHeader(http.StatusNotFound)
		_, _ = iw.Write([]byte("custom 404"))
		iw.replay404()

		if rec.Code != http.StatusNotFound || rec.Body.String() != "custom 404" {
			t.Fatalf("got %d %q", rec.Code, rec.Body.String())
		}
		wantVary := []string{"Origin", "Cookie", "Accept"}
		if got := splitVaryTokens(rec.Header().Values("Vary")); !slices.Equal(got, wantVary) {
			t.Fatalf("Vary = %v, want %v", got, wantVary)
		}
		cookies := rec.Header().Values("Set-Cookie")
		if len(cookies) != 2 || !strings.Contains(cookies[0], "session=outer-sess") || !strings.Contains(cookies[1], "flash=missing") {
			t.Fatalf("Set-Cookie = %v, want outer session + inner flash", cookies)
		}
		if got := rec.Header().Get("X-Replace-Me"); got != "inner-404" {
			t.Fatalf("X-Replace-Me = %q, want inner-404", got)
		}
	})
}

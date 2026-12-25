package response_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/response"
	"github.com/cicadalabsmv/cicadel/pkg/signing"
)

func TestNegotiateAndAccepts(t *testing.T) {
	tests := []struct {
		name   string
		accept string
		offers []string
		want   string
		ok     bool
	}{
		{
			name:   "no accept header picks first offer",
			accept: "",
			offers: []string{"text/html", "application/json"},
			want:   "text/html",
			ok:     true,
		},
		{
			name:   "quality precedence",
			accept: "text/html;q=0.5, application/json;q=0.9",
			offers: []string{"text/html", "application/json"},
			want:   "application/json",
			ok:     true,
		},
		{
			name:   "exact beats wildcard on tie",
			accept: "*/*, application/json",
			offers: []string{"text/html", "application/json"},
			want:   "application/json",
			ok:     true,
		},
		{
			name:   "subtype wildcard beats star wildcard",
			accept: "text/*;q=0.8, */*;q=0.8",
			offers: []string{"application/json", "text/plain"},
			want:   "text/plain",
			ok:     true,
		},
		{
			name:   "explicit q=0 rejects even with star wildcard",
			accept: "text/html;q=0, */*;q=1",
			offers: []string{"text/html", "application/json"},
			want:   "application/json",
			ok:     true,
		},
		{
			name:   "explicit q=0 rejects sole offer",
			accept: "text/html;q=0, */*;q=1",
			offers: []string{"text/html"},
			want:   "",
			ok:     false,
		},
		{
			name:   "server order breaks equal q and specificity",
			accept: "application/json, text/html",
			offers: []string{"text/html", "application/json"},
			want:   "text/html",
			ok:     true,
		},
		{
			name:   "case insensitive",
			accept: "APPLICATION/JSON; Q=1.0",
			offers: []string{"text/html", "application/json"},
			want:   "application/json",
			ok:     true,
		},
		{
			name:   "unacceptable returns false",
			accept: "image/png",
			offers: []string{"text/html", "application/json"},
			want:   "",
			ok:     false,
		},
		{
			name:   "malformed ranges ignored safely",
			accept: "not-a-media-type, application/json;q=bad, text/plain;q=0.7",
			offers: []string{"application/json", "text/plain"},
			want:   "text/plain",
			ok:     true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/", nil)
			if tc.accept != "" {
				r.Header.Set("Accept", tc.accept)
			}
			got, ok := response.Negotiate(r, tc.offers...)
			if ok != tc.ok || got != tc.want {
				t.Fatalf("Negotiate(%q, %v) = (%q, %v), want (%q, %v)", tc.accept, tc.offers, got, ok, tc.want, tc.ok)
			}
		})
	}

	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("Accept", "application/json")
	w := httptest.NewRecorder()
	got, ok := response.NegotiateVary(w, r, "text/html", "application/json")
	if !ok || got != "application/json" {
		t.Fatalf("NegotiateVary = (%q, %v)", got, ok)
	}
	if vary := w.Header().Get("Vary"); vary != "Accept" {
		t.Fatalf("Vary = %q, want Accept", vary)
	}
	if !response.Accepts(r, "application/json") || response.Accepts(r, "text/html") {
		t.Fatalf("Accepts mismatch")
	}
}

func TestTextNoContentRedirectsAndClientIP(t *testing.T) {
	w := httptest.NewRecorder()
	if err := response.Text(w, http.StatusCreated, "hello"); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusCreated || w.Body.String() != "hello" || w.Header().Get("Content-Type") != "text/plain; charset=utf-8" || w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("unexpected Text response: %d %q %v", w.Code, w.Body.String(), w.Header())
	}

	w2 := httptest.NewRecorder()
	response.NoContent(w2)
	if w2.Code != http.StatusNoContent || w2.Body.Len() != 0 {
		t.Fatalf("unexpected NoContent response: %d %d", w2.Code, w2.Body.Len())
	}

	r := httptest.NewRequest("GET", "/old", nil)
	w3 := httptest.NewRecorder()
	if err := response.RedirectStatus(w3, r, "/new?a=1", http.StatusMovedPermanently); err != nil {
		t.Fatal(err)
	}
	if w3.Code != http.StatusMovedPermanently || w3.Header().Get("Location") != "/new?a=1" {
		t.Fatalf("unexpected RedirectStatus: %d %q", w3.Code, w3.Header().Get("Location"))
	}
	if err := response.RedirectStatus(httptest.NewRecorder(), r, "/new", http.StatusOK); err == nil {
		t.Fatal("non-3xx redirect status accepted")
	}
	if err := response.RedirectStatus(httptest.NewRecorder(), r, "https://evil.test", http.StatusFound); err == nil {
		t.Fatal("external URL accepted by RedirectStatus")
	}

	allowed := []string{"app.example.com", ".trusted.example"}
	for _, good := range []string{
		"/dashboard",
		"https://app.example.com/ok",
		"https://APP.EXAMPLE.COM:443/ok",
		"https://trusted.example/a",
		"https://sub.trusted.example/b",
	} {
		if !response.SafeURL(good, allowed) {
			t.Fatalf("SafeURL(%q) = false, want true", good)
		}
	}
	for _, bad := range []string{
		"",
		"//evil.test",
		"http://app.example.com/insecure",
		"https://evil-trusted.example/x",
		"https://user@app.example.com/x",
		"javascript:alert(1)",
		"https://app.example.com/\r\nSet-Cookie: a=b",
		"https://app.example.com\\@evil.test",
	} {
		if response.SafeURL(bad, allowed) {
			t.Fatalf("SafeURL(%q) = true, want false", bad)
		}
	}
	w4 := httptest.NewRecorder()
	if err := response.SafeRedirect(w4, r, "https://sub.trusted.example/welcome", allowed, 0); err != nil {
		t.Fatal(err)
	}
	if w4.Code != http.StatusSeeOther || w4.Header().Get("Location") != "https://sub.trusted.example/welcome" {
		t.Fatalf("unexpected SafeRedirect: %d %q", w4.Code, w4.Header().Get("Location"))
	}
	if err := response.SafeRedirect(httptest.NewRecorder(), r, "https://evil.test/", allowed, http.StatusFound); err == nil {
		t.Fatal("untrusted host accepted by SafeRedirect")
	}

	for _, tc := range []struct {
		remote string
		want   string
		ok     bool
	}{
		{"198.51.100.4:54321", "198.51.100.4", true},
		{"[::ffff:198.51.100.4]:443", "198.51.100.4", true},
		{"[2001:db8::1]:8080", "2001:db8::1", true},
		{"2001:db8::2", "2001:db8::2", true},
		{"not-an-ip", "", false},
	} {
		req := httptest.NewRequest("GET", "/", nil)
		req.RemoteAddr = tc.remote
		addr, ok := response.ClientIP(req)
		if ok != tc.ok || (ok && addr.String() != tc.want) {
			t.Fatalf("ClientIP(%q) = (%v, %v), want (%q, %v)", tc.remote, addr, ok, tc.want, tc.ok)
		}
	}
}

func TestCookiesAndSignedCookies(t *testing.T) {
	w := httptest.NewRecorder()
	if err := response.SetCookie(w, "theme", "dark", response.CookieOptions{MaxAge: time.Hour}); err != nil {
		t.Fatal(err)
	}
	cookies := w.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("expected 1 cookie, got %d", len(cookies))
	}
	c := cookies[0]
	if c.Name != "theme" || c.Value != "dark" || !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.MaxAge != 3600 {
		t.Fatalf("unexpected cookie defaults: %+v", c)
	}

	// Rejects unsafe configurations and invalid names/values.
	if err := response.SetCookie(httptest.NewRecorder(), "bad name", "ok", response.CookieOptions{}); err == nil {
		t.Fatal("accepted invalid cookie name")
	}
	if err := response.SetCookie(httptest.NewRecorder(), "ok", "bad;value", response.CookieOptions{}); err == nil {
		t.Fatal("accepted invalid cookie value")
	}
	if err := response.SetCookie(httptest.NewRecorder(), "ok", "val", response.CookieOptions{SameSite: http.SameSiteNoneMode, AllowInsecure: true}); err == nil {
		t.Fatal("accepted SameSite=None without Secure")
	}

	wc := httptest.NewRecorder()
	if err := response.ClearCookie(wc, "theme", response.CookieOptions{Path: "/app"}); err != nil {
		t.Fatal(err)
	}
	cleared := wc.Result().Cookies()[0]
	if cleared.MaxAge != -1 || cleared.Path != "/app" || !cleared.Secure || !cleared.HttpOnly {
		t.Fatalf("unexpected cleared cookie: %+v", cleared)
	}

	// Signed cookie lifecycle + key rotation + tamper + cross-name replay protection.
	oldKey := signing.GenerateKey()
	newKey := signing.GenerateKey()
	ring1, err := signing.NewKeyring(signing.Keys{Current: oldKey})
	if err != nil {
		t.Fatal(err)
	}
	ring2, err := signing.NewKeyring(signing.Keys{Current: newKey, Fallbacks: []string{oldKey}})
	if err != nil {
		t.Fatal(err)
	}

	req1 := httptest.NewRequest("POST", "/", nil).WithContext(signing.WithKeyring(context.Background(), ring1))
	ws := httptest.NewRecorder()
	if err := response.SetSignedCookie(ws, req1, "prefs", "locale", "en-US", response.CookieOptions{MaxAge: time.Hour}); err != nil {
		t.Fatal(err)
	}
	signed := ws.Result().Cookies()[0]

	// Verifies with rotated keyring containing old key as fallback.
	req2 := httptest.NewRequest("GET", "/", nil).WithContext(signing.WithKeyring(context.Background(), ring2))
	req2.AddCookie(signed)
	val, err := response.SignedCookie(req2, "prefs", "locale", time.Hour)
	if err != nil || val != "en-US" {
		t.Fatalf("SignedCookie with rotated keyring = (%q, %v)", val, err)
	}

	// Rejects wrong purpose.
	if _, err := response.SignedCookie(req2, "other", "locale", time.Hour); !errors.Is(err, signing.ErrInvalid) {
		t.Fatalf("wrong purpose error = %v, want ErrInvalid", err)
	}

	// Rejects cross-cookie-name replay.
	reqReplay := httptest.NewRequest("GET", "/", nil).WithContext(signing.WithKeyring(context.Background(), ring2))
	reqReplay.AddCookie(&http.Cookie{Name: "other_cookie", Value: signed.Value})
	if _, err := response.SignedCookie(reqReplay, "prefs", "other_cookie", time.Hour); !errors.Is(err, signing.ErrInvalid) {
		t.Fatalf("cross-name replay error = %v, want ErrInvalid", err)
	}

	// Rejects tampered value.
	reqTampered := httptest.NewRequest("GET", "/", nil).WithContext(signing.WithKeyring(context.Background(), ring2))
	reqTampered.AddCookie(&http.Cookie{Name: "locale", Value: signed.Value + "x"})
	if _, err := response.SignedCookie(reqTampered, "prefs", "locale", time.Hour); !errors.Is(err, signing.ErrInvalid) {
		t.Fatalf("tampered error = %v, want ErrInvalid", err)
	}

	// Missing cookie returns http.ErrNoCookie.
	reqMissing := httptest.NewRequest("GET", "/", nil).WithContext(signing.WithKeyring(context.Background(), ring2))
	if _, err := response.SignedCookie(reqMissing, "prefs", "locale", time.Hour); !errors.Is(err, http.ErrNoCookie) {
		t.Fatalf("missing cookie error = %v, want http.ErrNoCookie", err)
	}

	// Missing keyring returns signing.ErrNoKey.
	reqNoKey := httptest.NewRequest("POST", "/", nil)
	if err := response.SetSignedCookie(httptest.NewRecorder(), reqNoKey, "prefs", "locale", "en", response.CookieOptions{}); !errors.Is(err, signing.ErrNoKey) {
		t.Fatalf("missing keyring error = %v, want signing.ErrNoKey", err)
	}
}

func TestSSEFramingErrorsAndCancellation(t *testing.T) {
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/events", nil)
	r.Header.Set("Last-Event-ID", "41")
	if got := response.LastEventID(r); got != "41" {
		t.Fatalf("LastEventID = %q", got)
	}
	rBad := httptest.NewRequest("GET", "/events", nil)
	rBad.Header.Set("Last-Event-ID", "41\r\nEvil: 1")
	if got := response.LastEventID(rBad); got != "" {
		t.Fatalf("malformed LastEventID accepted: %q", got)
	}

	err := response.SSE(w, r, func(s *response.SSEWriter) error {
		if err := s.Comment("heartbeat"); err != nil {
			return err
		}
		if err := s.Send(response.SSEEvent{
			ID:    "42",
			Event: "message",
			Retry: 2500 * time.Millisecond,
			Data:  "line1\r\nline2\rline3\nline4",
		}); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); ct != "text/event-stream; charset=utf-8" {
		t.Fatalf("Content-Type = %q", ct)
	}
	if w.Header().Get("Cache-Control") != "no-cache" || w.Header().Get("X-Accel-Buffering") != "no" || w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("unexpected SSE headers: %v", w.Header())
	}
	wantBody := ": heartbeat\n\nid: 42\nevent: message\nretry: 2500\ndata: line1\ndata: line2\ndata: line3\ndata: line4\n\n"
	if w.Body.String() != wantBody {
		t.Fatalf("body =\n%q\nwant:\n%q", w.Body.String(), wantBody)
	}

	// Rejects CR/LF injection in ID and Event before committing headers -> 500.
	for _, ev := range []response.SSEEvent{
		{ID: "1\ndata: forged", Data: "ok"},
		{Event: "msg\r\ndata: forged", Data: "ok"},
		{Retry: -time.Second, Data: "ok"},
	} {
		wErr := httptest.NewRecorder()
		err := response.SSE(wErr, httptest.NewRequest("GET", "/events", nil), func(s *response.SSEWriter) error {
			return s.Send(ev)
		})
		if err == nil || wErr.Code != http.StatusInternalServerError {
			t.Fatalf("invalid event %+v -> err=%v status=%d", ev, err, wErr.Code)
		}
	}

	// Context cancellation stops further writes cleanly.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	wCancel := httptest.NewRecorder()
	err = response.SSE(wCancel, httptest.NewRequest("GET", "/events", nil).WithContext(ctx), func(s *response.SSEWriter) error {
		return s.Send(response.SSEEvent{Data: "never"})
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

func FuzzNegotiate(f *testing.F) {
	f.Add("text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	f.Add("application/json;q=0, */*;q=1")
	f.Add(";;;,,,===")
	f.Add("*/*;q=1.000")
	f.Fuzz(func(t *testing.T, accept string) {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("Accept", accept)
		got, ok := response.Negotiate(r, "text/html", "application/json", "text/plain")
		if ok && got != "text/html" && got != "application/json" && got != "text/plain" {
			t.Fatalf("unexpected negotiated offer %q", got)
		}
	})
}

func FuzzLocalPath(f *testing.F) {
	f.Add("/articles/1?page=2")
	f.Add("//evil.test")
	f.Add("/\t/evil.test")
	f.Add("/\\evil.test")
	f.Add("https://example.com")
	f.Fuzz(func(t *testing.T, target string) {
		if response.LocalPath(target) {
			if !strings.HasPrefix(target, "/") || strings.HasPrefix(target, "//") || strings.ContainsAny(target, "\\\r\n\t ") {
				t.Fatalf("LocalPath accepted unsafe target %q", target)
			}
		}
	})
}

func FuzzSafeURL(f *testing.F) {
	f.Add("/local")
	f.Add("https://sub.example.com/path")
	f.Add("https://evil-example.com/path")
	f.Add("http://example.com/path")
	f.Add("javascript:alert(1)")
	f.Fuzz(func(t *testing.T, target string) {
		allowed := []string{"app.test", ".example.com"}
		if response.SafeURL(target, allowed) {
			if strings.ContainsAny(target, "\\\r\n\t ") {
				t.Fatalf("SafeURL accepted control/backslash target %q", target)
			}
		}
	})
}

func FuzzContentDisposition(f *testing.F) {
	f.Add("attachment", "report.pdf")
	f.Add("inline", "../../etc/passwd\r\nX-Injected: 1")
	f.Add("other", "résumé \"2026\".docx")
	f.Fuzz(func(t *testing.T, disp, name string) {
		got := response.ContentDisposition(disp, name)
		if strings.ContainsAny(got, "\r\n\x00") {
			t.Fatalf("ContentDisposition produced header injection: %q", got)
		}
		if !strings.HasPrefix(got, "attachment; filename=") && !strings.HasPrefix(got, "inline; filename=") {
			t.Fatalf("unexpected ContentDisposition format: %q", got)
		}
	})
}

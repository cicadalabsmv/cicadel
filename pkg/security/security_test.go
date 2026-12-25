package security

import (
	"errors"
	"github.com/alexedwards/scs/v2/memstore"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/http/httptrace"
	"net/textproto"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alexedwards/scs/v2"
)

func TestSessionOptions(t *testing.T) {
	s := NewSessionsWithOptions(memstore.NewWithCleanupInterval(0), SessionOptions{
		Secure: true, Lifetime: 2 * time.Hour, IdleTimeout: 20 * time.Minute,
		CookieName: "app_session", SameSite: http.SameSiteStrictMode,
	})
	if s.Lifetime != 2*time.Hour || s.IdleTimeout != 20*time.Minute ||
		s.Cookie.Name != "app_session" || !s.Cookie.Secure || !s.Cookie.HttpOnly ||
		s.Cookie.SameSite != http.SameSiteStrictMode || !s.HashTokenInStore {
		t.Fatalf("session options not applied: %+v", s.SessionManager)
	}
}

func TestSessionAndCSRF(t *testing.T) {
	s := NewSessions(memstore.NewWithCleanupInterval(0), false)
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			io.WriteString(w, s.CSRFToken(r.Context()))
		case "/login":
			if e := s.Login(r.Context(), 42); e != nil {
				t.Error(e)
			}
		case "/logout":
			if e := s.Logout(r.Context()); e != nil {
				t.Error(e)
			}
		case "/private":
			if s.UserID(r.Context()) != 42 {
				w.WriteHeader(401)
			}
		}
	})
	server := httptest.NewServer(s.LoadAndSave(s.CSRF(h)))
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := server.Client()
	client.Jar = jar
	get := func(path string) (int, string) {
		res, e := client.Get(server.URL + path)
		if e != nil {
			t.Fatal(e)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}
	post := func(path, token string) int {
		res, e := client.PostForm(server.URL+path, url.Values{"csrf_token": {token}})
		if e != nil {
			t.Fatal(e)
		}
		res.Body.Close()
		return res.StatusCode
	}
	_, token := get("/token")
	u, _ := url.Parse(server.URL)
	old := jar.Cookies(u)[0]
	if status := post("/login", ""); status != 403 {
		t.Fatal(status)
	}
	if status := post("/login", token); status != 200 {
		t.Fatal(status)
	}
	if jar.Cookies(u)[0].Value == old.Value {
		t.Fatal("session not rotated")
	}
	if status, _ := get("/private"); status != 200 {
		t.Fatal(status)
	}
	if status := post("/logout", token); status != 403 {
		t.Fatal("pre-login CSRF token remained valid")
	}
	_, token = get("/token")
	if status := post("/logout", token); status != 200 {
		t.Fatal(status)
	}
	if status, _ := get("/private"); status != 401 {
		t.Fatal(status)
	}
	req, _ := http.NewRequest("GET", server.URL+"/private", nil)
	req.AddCookie(old)
	res, e := http.DefaultClient.Do(req)
	if e != nil {
		t.Fatal(e)
	}
	defer res.Body.Close()
	if res.StatusCode != 401 {
		t.Fatal("old session valid after rotation")
	}
}
func TestPasswords(t *testing.T) {
	hash, e := HashPassword("a strong passphrase")
	if e != nil || !CheckPassword(hash, "a strong passphrase") || CheckPassword(hash, "wrong") {
		t.Fatal("password verification failed")
	}
	for _, pw := range []string{"short", strings.Repeat("a", 73)} {
		if _, e := HashPassword(pw); e == nil {
			t.Fatal("invalid password accepted")
		}
	}
}

type countingStore struct {
	scs.Store
	commits atomic.Int64
}

func (c *countingStore) Commit(token string, b []byte, expiry time.Time) error {
	c.commits.Add(1)
	return c.Store.Commit(token, b, expiry)
}

func TestSessionIdleTouchThrottling(t *testing.T) {
	store := &countingStore{Store: memstore.NewWithCleanupInterval(0)}
	now := time.Now()
	s := NewSessionsWithOptions(store, SessionOptions{
		Secure:        false,
		Lifetime:      time.Hour,
		IdleTimeout:   30 * time.Minute,
		TouchInterval: 5 * time.Minute,
	})
	s.now = func() time.Time { return now }

	mux := http.NewServeMux()
	mux.HandleFunc("GET /init", func(w http.ResponseWriter, r *http.Request) {
		s.Put(r.Context(), "user_id", int64(7))
		_ = s.CSRFToken(r.Context())
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /read", func(w http.ResponseWriter, r *http.Request) {
		if s.UserID(r.Context()) != 7 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		// Reading CSRF token & popping an absent flash key must not trigger a write.
		_ = s.CSRFToken(r.Context())
		_ = s.PopString(r.Context(), "cicadel_flash")
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /mutate", func(w http.ResponseWriter, r *http.Request) {
		s.Put(r.Context(), "flash", "saved")
		w.WriteHeader(http.StatusOK)
	})

	srv := httptest.NewServer(s.LoadAndSave(mux))
	defer srv.Close()
	jar, _ := cookiejar.New(nil)
	client := srv.Client()
	client.Jar = jar

	// 1. Initial write commits once.
	res, err := client.Get(srv.URL + "/init")
	if err != nil || res.StatusCode != 200 {
		t.Fatalf("init: %v %v", res, err)
	}
	res.Body.Close()
	if got := store.commits.Load(); got != 1 {
		t.Fatalf("expected 1 commit after /init, got %d", got)
	}

	// 2. 10 read-only GETs within TouchInterval produce 0 commits and 0 Set-Cookie headers.
	for i := range 10 {
		now = now.Add(10 * time.Second)
		res, err := client.Get(srv.URL + "/read")
		if err != nil || res.StatusCode != 200 {
			t.Fatalf("read %d: %v %v", i, res, err)
		}
		if sc := res.Header.Get("Set-Cookie"); sc != "" {
			t.Fatalf("read %d unexpectedly emitted Set-Cookie: %q", i, sc)
		}
		res.Body.Close()
	}
	if got := store.commits.Load(); got != 1 {
		t.Fatalf("expected 0 commits on 10 read-only GETs, total commits = %d", got)
	}

	// 3. After TouchInterval elapses, a read-only GET refreshes the idle timeout once.
	now = now.Add(6 * time.Minute)
	res, err = client.Get(srv.URL + "/read")
	if err != nil || res.StatusCode != 200 {
		t.Fatalf("post-interval read: %v %v", res, err)
	}
	if sc := res.Header.Get("Set-Cookie"); sc == "" {
		t.Fatal("expected Set-Cookie refresh after TouchInterval elapsed")
	}
	res.Body.Close()
	if got := store.commits.Load(); got != 2 {
		t.Fatalf("expected 2 commits after TouchInterval refresh, got %d", got)
	}

	// 4. Actual session mutation always commits immediately even within TouchInterval.
	now = now.Add(1 * time.Second)
	res, err = client.Get(srv.URL + "/mutate")
	if err != nil || res.StatusCode != 200 {
		t.Fatalf("mutate: %v %v", res, err)
	}
	res.Body.Close()
	if got := store.commits.Load(); got != 3 {
		t.Fatalf("expected 3 commits after mutation, got %d", got)
	}
}

type statusRecordingWriter struct {
	header  http.Header
	headers []http.Header
	codes   []int
}

func (w *statusRecordingWriter) Header() http.Header {
	if w.header == nil {
		w.header = make(http.Header)
	}
	return w.header
}

func (w *statusRecordingWriter) WriteHeader(code int) {
	w.codes = append(w.codes, code)
	w.headers = append(w.headers, w.Header().Clone())
}

func (w *statusRecordingWriter) Write(p []byte) (int, error) {
	if len(w.codes) == 0 {
		w.WriteHeader(http.StatusOK)
	}
	return len(p), nil
}

func TestSessionEarlyHintsDoesNotCommitPrematurely(t *testing.T) {
	s := NewSessions(memstore.NewWithCleanupInterval(0), false)

	// 1. Live HTTP server check: 103 Early Hints before session mutation does
	// not prematurely commit the session; 200 OK carries Set-Cookie and persists.
	mux := http.NewServeMux()
	mux.HandleFunc("GET /hints", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Link", "</static/app.css>; rel=preload; as=style")
		w.WriteHeader(http.StatusEarlyHints)
		s.Put(r.Context(), "after_103", "saved")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok")
	})
	mux.HandleFunc("GET /check", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, s.GetString(r.Context(), "after_103"))
	})

	srv := httptest.NewServer(s.LoadAndSave(mux))
	defer srv.Close()
	jar, _ := cookiejar.New(nil)
	client := srv.Client()
	client.Jar = jar

	var got103 bool
	var hintSetCookie string
	trace := &httptrace.ClientTrace{
		Got1xxResponse: func(code int, header textproto.MIMEHeader) error {
			if code == http.StatusEarlyHints {
				got103 = true
				hintSetCookie = header.Get("Set-Cookie")
			}
			return nil
		},
	}
	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(t.Context(), trace), http.MethodGet, srv.URL+"/hints", nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if !got103 {
		t.Fatal("expected 103 Early Hints response")
	}
	if hintSetCookie != "" {
		t.Fatalf("103 response unexpectedly carried Set-Cookie: %q", hintSetCookie)
	}
	if res.StatusCode != http.StatusOK || string(body) != "ok" {
		t.Fatalf("unexpected 200 response: status=%d body=%q", res.StatusCode, body)
	}
	if len(res.Header.Values("Set-Cookie")) == 0 {
		t.Fatal("200 response missing Set-Cookie after 103 Early Hints")
	}

	res2, err := client.Get(srv.URL + "/check")
	if err != nil {
		t.Fatal(err)
	}
	body2, _ := io.ReadAll(res2.Body)
	res2.Body.Close()
	if string(body2) != "saved" {
		t.Fatalf("session mutation after 103 was not persisted: got %q, want %q", body2, "saved")
	}

	// 2. 101 Switching Protocols is a final response header and must commit.
	rec := &statusRecordingWriter{}
	h101 := s.LoadAndSave(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.Put(r.Context(), "upgrade", "yes")
		w.WriteHeader(http.StatusSwitchingProtocols)
	}))
	h101.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ws", nil))
	if len(rec.codes) != 1 || rec.codes[0] != http.StatusSwitchingProtocols {
		t.Fatalf("codes = %v", rec.codes)
	}
	if len(rec.headers[0].Values("Set-Cookie")) == 0 {
		t.Fatal("101 Switching Protocols did not commit Set-Cookie before WriteHeader")
	}
}

func TestSessionFlushBeforeWriteEmitsSetCookie(t *testing.T) {
	s := NewSessions(memstore.NewWithCleanupInterval(0), false)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /flush", func(w http.ResponseWriter, r *http.Request) {
		s.Put(r.Context(), "flushed", "yes")
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Errorf("ResponseController.Flush failed: %v", err)
			return
		}
		_, _ = io.WriteString(w, "streamed")
	})
	mux.HandleFunc("GET /check", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, s.GetString(r.Context(), "flushed"))
	})

	srv := httptest.NewServer(s.LoadAndSave(mux))
	defer srv.Close()
	jar, _ := cookiejar.New(nil)
	client := srv.Client()
	client.Jar = jar

	res, err := client.Get(srv.URL + "/flush")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || string(body) != "streamed" {
		t.Fatalf("unexpected response: status=%d body=%q", res.StatusCode, body)
	}
	if len(res.Header.Values("Set-Cookie")) == 0 {
		t.Fatal("Set-Cookie dropped when ResponseController.Flush ran before Write")
	}

	res2, err := client.Get(srv.URL + "/check")
	if err != nil {
		t.Fatal(err)
	}
	body2, _ := io.ReadAll(res2.Body)
	res2.Body.Close()
	if string(body2) != "yes" {
		t.Fatalf("session state after Flush before Write not persisted: got %q, want %q", body2, "yes")
	}

	// Underlying writer without http.Flusher still reports http.ErrNotSupported.
	var flushErr error
	rec := &statusRecordingWriter{}
	h := s.LoadAndSave(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.Put(r.Context(), "k", "v")
		flushErr = http.NewResponseController(w).Flush()
	}))
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if !errors.Is(flushErr, http.ErrNotSupported) {
		t.Fatalf("expected http.ErrNotSupported for non-flusher writer, got %v", flushErr)
	}
}

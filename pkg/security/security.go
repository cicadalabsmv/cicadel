// Package security supplies session transitions, CSRF and password primitives.
package security

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"reflect"
	"sync"
	"sync/atomic"
	"time"

	"github.com/alexedwards/scs/v2"
	"github.com/cicadalabsmv/cicadel/pkg/middleware/bodylimit"
	"golang.org/x/crypto/bcrypt"
)

const (
	maxTouchCacheEntries = 65536
	maxDefaultTouchInterval = 5 * time.Minute
)

type Sessions struct {
	*scs.SessionManager
	defaultTrustedOrigins []compiledOrigin
	touchInterval         time.Duration
	touched               sync.Map // map[string]int64 (unix nano)
	touchedCount          atomic.Int32
	now                   func() time.Time
}

func NewSessions(store scs.Store, secure bool) *Sessions {
	return NewSessionsWithOptions(store, SessionOptions{Secure: secure})
}

// SessionOptions controls browser session expiry and cookie policy. Zero
// durations use the framework defaults. Keep IdleTimeout below Lifetime when
// configuring both; the underlying SCS manager enforces expiry.
type SessionOptions struct {
	Secure      bool
	Lifetime    time.Duration
	IdleTimeout time.Duration
	// TouchInterval throttles sliding IdleTimeout writes on unmodified
	// read-only requests. Zero uses min(IdleTimeout/6, 5m); a negative value
	// disables throttling and commits every read-only request.
	TouchInterval time.Duration
	CookieName string
	SameSite   http.SameSite
	// CSRFTrustedOrigins lists default cross-origin browser origins permitted
	// to submit state-changing requests via Sessions.CSRF (and via
	// Sessions.CSRFWithOptions when CSRFOptions.TrustedOrigins is nil), such as
	// "https://app.example.com" or wildcard subdomains "https://*.example.com".
	CSRFTrustedOrigins []string
}

// NewSessionsWithOptions creates a session manager for any SCS store. A
// PostgreSQL store is the standard durable choice; memory is process-local.
func NewSessionsWithOptions(store scs.Store, opts SessionOptions) *Sessions {
	s := scs.New()
	s.Store = store
	s.Lifetime = 12 * time.Hour
	s.IdleTimeout = 30 * time.Minute
	if opts.Lifetime > 0 {
		s.Lifetime = opts.Lifetime
	}
	if opts.IdleTimeout > 0 {
		s.IdleTimeout = opts.IdleTimeout
	}
	s.HashTokenInStore = true
	s.Cookie.Name = "cicadel_session"
	if opts.CookieName != "" {
		s.Cookie.Name = opts.CookieName
	}
	s.Cookie.HttpOnly = true
	s.Cookie.Secure = opts.Secure
	s.Cookie.SameSite = http.SameSiteLaxMode
	if opts.SameSite != 0 {
		s.Cookie.SameSite = opts.SameSite
	}
	s.Cookie.Path = "/"
	s.ErrorFunc = func(w http.ResponseWriter, r *http.Request, e error) { http.Error(w, "Internal Server Error", 500) }

	touchInterval := opts.TouchInterval
	if touchInterval == 0 && s.IdleTimeout > 0 {
		touchInterval = min(s.IdleTimeout/6, maxDefaultTouchInterval)
	} else if touchInterval < 0 {
		touchInterval = 0
	}
	return &Sessions{
		SessionManager:        s,
		defaultTrustedOrigins: compileTrustedOrigins(opts.CSRFTrustedOrigins),
		touchInterval:         touchInterval,
		now:                   time.Now,
	}
}

// loadedKey marks a request whose session this manager already loads and saves.
type loadedKey struct{ manager *scs.SessionManager }

type sessionSnapshot struct {
	active   bool
	token    string
	deadline time.Time
	keys     []string
	vals     []any
}

type sessionResponseWriter struct {
	http.ResponseWriter
	request  *http.Request
	sessions *Sessions
	snap     sessionSnapshot
	written  bool
}

var sessionRWPool = sync.Pool{
	New: func() any {
		return &sessionResponseWriter{}
	},
}

func (sw *sessionResponseWriter) commit() {
	if sw.written {
		return
	}
	sw.written = true
	sw.sessions.commitAndWriteSessionCookie(sw.ResponseWriter, sw.request, &sw.snap)
}

func (sw *sessionResponseWriter) Write(b []byte) (int, error) {
	if !sw.written {
		sw.commit()
	}
	return sw.ResponseWriter.Write(b)
}

func (sw *sessionResponseWriter) WriteHeader(code int) {
	if code >= 100 && code < 200 && code != http.StatusSwitchingProtocols {
		sw.ResponseWriter.WriteHeader(code)
		return
	}
	if !sw.written {
		sw.commit()
	}
	sw.ResponseWriter.WriteHeader(code)
}

// Flush commits any pending session cookie before flushing the underlying
// ResponseWriter.
func (sw *sessionResponseWriter) Flush() {
	_ = sw.FlushError()
}

// FlushError commits any pending session cookie before flushing the underlying
// ResponseWriter, preserving http.ErrNotSupported for http.ResponseController.
func (sw *sessionResponseWriter) FlushError() error {
	if !sw.written {
		sw.commit()
	}
	return http.NewResponseController(sw.ResponseWriter).Flush()
}

// PendingSetCookie reports whether this session middleware will write a
// Set-Cookie header when response headers are committed. Compression middleware
// inside LoadAndSave checks this through ResponseWriter unwrapping so BREACH
// protection applies on initial session creation.
func (sw *sessionResponseWriter) PendingSetCookie() bool {
	if sw.written || sw.sessions == nil || sw.request == nil {
		return false
	}
	ctx := sw.request.Context()
	switch sw.sessions.Status(ctx) {
	case scs.Modified:
		return !sw.sessions.skipTouchCommit(ctx, &sw.snap, sw.sessions.currentTime())
	case scs.Destroyed:
		return true
	default:
		return false
	}
}

func (sw *sessionResponseWriter) Unwrap() http.ResponseWriter {
	return sw.ResponseWriter
}

func (s *Sessions) currentTime() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s *Sessions) recordTouch(token string, now time.Time) {
	if token == "" || s.touchInterval <= 0 {
		return
	}
	if _, existed := s.touched.Swap(token, now.UnixNano()); !existed {
		if s.touchedCount.Add(1) > maxTouchCacheEntries {
			// Clear the cache to enforce a strict memory bound; next reads
			// fail closed and refresh once.
			s.touched.Clear()
			s.touchedCount.Store(0)
			s.touched.Store(token, now.UnixNano())
			s.touchedCount.Store(1)
		}
	}
}

func (s *Sessions) captureSnapshot(ctx context.Context, cookieToken string) sessionSnapshot {
	if cookieToken == "" || s.IdleTimeout <= 0 || s.touchInterval <= 0 {
		return sessionSnapshot{}
	}
	if s.Token(ctx) != cookieToken {
		return sessionSnapshot{}
	}
	keys := s.Keys(ctx)
	vals := make([]any, len(keys))
	for i, k := range keys {
		vals[i] = s.Get(ctx, k)
	}
	return sessionSnapshot{
		active:   true,
		token:    cookieToken,
		deadline: s.Deadline(ctx),
		keys:     keys,
		vals:     vals,
	}
}

func (s *Sessions) unchanged(ctx context.Context, snap *sessionSnapshot) bool {
	if !snap.active {
		return false
	}
	if s.Token(ctx) != snap.token || !s.Deadline(ctx).Equal(snap.deadline) {
		return false
	}
	keys := s.Keys(ctx)
	if len(keys) != len(snap.keys) {
		return false
	}
	for i, k := range keys {
		if k != snap.keys[i] {
			return false
		}
		if !sameSessionVal(s.Get(ctx, k), snap.vals[i]) {
			return false
		}
	}
	return true
}

func sameSessionVal(a, b any) bool {
	if a == nil || b == nil {
		return a == b
	}
	switch av := a.(type) {
	case string:
		bv, ok := b.(string)
		return ok && av == bv
	case int64:
		bv, ok := b.(int64)
		return ok && av == bv
	case int:
		bv, ok := b.(int)
		return ok && av == bv
	case bool:
		bv, ok := b.(bool)
		return ok && av == bv
	}
	return reflect.DeepEqual(a, b)
}

func (s *Sessions) skipTouchCommit(ctx context.Context, snap *sessionSnapshot, now time.Time) bool {
	if !snap.active || s.touchInterval <= 0 || !s.unchanged(ctx, snap) {
		return false
	}
	if ts, ok := s.touched.Load(snap.token); ok {
		return now.Sub(time.Unix(0, ts.(int64))) < s.touchInterval
	}
	return false
}

func (s *Sessions) commitAndWriteSessionCookie(w http.ResponseWriter, r *http.Request, snap *sessionSnapshot) {
	ctx := r.Context()
	switch s.Status(ctx) {
	case scs.Modified:
		now := s.currentTime()
		if s.skipTouchCommit(ctx, snap, now) {
			return
		}
		token, expiry, err := s.Commit(ctx)
		if err != nil {
			s.ErrorFunc(w, r, err)
			return
		}
		s.recordTouch(token, now)
		if snap.token != "" && snap.token != token {
			s.touched.Delete(snap.token)
		}
		s.WriteSessionCookie(ctx, w, token, expiry)
	case scs.Destroyed:
		if snap.token != "" {
			s.touched.Delete(snap.token)
		}
		s.WriteSessionCookie(ctx, w, "", time.Time{})
	}
}

// LoadAndSave loads the session before next and saves it once afterwards. It is
// safe to nest: when an outer LoadAndSave of the same Sessions already wraps the
// request, as with a project-wide session middleware around the accounts pages,
// the inner one only calls next, so the session is committed and its cookie
// written exactly once.
//
// When IdleTimeout is enabled and a request reads an existing session without
// modifying any keys or deadline, sliding-timeout store commits and Set-Cookie
// writes are throttled to at most once per TouchInterval (fail-closed: a
// session may expire up to TouchInterval earlier, never later).
func (s *Sessions) LoadAndSave(next http.Handler) http.Handler {
	key := loadedKey{s.SessionManager}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Context().Value(key) != nil {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Add("Vary", "Cookie")

		var token string
		if cookie, err := r.Cookie(s.Cookie.Name); err == nil {
			token = cookie.Value
		}

		ctx, err := s.Load(r.Context(), token)
		if err != nil {
			s.ErrorFunc(w, r, err)
			return
		}
		ctx = context.WithValue(ctx, key, true)
		sr := r.WithContext(ctx)

		sw := sessionRWPool.Get().(*sessionResponseWriter)
		sw.ResponseWriter = w
		sw.request = sr
		sw.sessions = s
		sw.snap = s.captureSnapshot(ctx, token)
		sw.written = false
		defer func() {
			sw.ResponseWriter = nil
			sw.request = nil
			sw.sessions = nil
			sw.snap = sessionSnapshot{}
			sw.written = false
			sessionRWPool.Put(sw)
		}()

		next.ServeHTTP(sw, sr)

		if !sw.written {
			s.commitAndWriteSessionCookie(w, sr, &sw.snap)
		}
	})
}

func (s *Sessions) Login(ctx context.Context, userID int64) error {
	if userID <= 0 {
		return fmt.Errorf("invalid user ID")
	}
	if e := s.RenewToken(ctx); e != nil {
		return e
	}
	if e := s.Clear(ctx); e != nil {
		return e
	}
	s.Put(ctx, "user_id", userID)
	return nil
}
func (s *Sessions) Logout(ctx context.Context) error { return s.Destroy(ctx) }
func (s *Sessions) UserID(ctx context.Context) int64 { return s.GetInt64(ctx, "user_id") }
func (s *Sessions) CSRFToken(ctx context.Context) string {
	if token := s.GetString(ctx, "csrf_token"); token != "" {
		return token
	}
	var b [32]byte
	if _, e := rand.Read(b[:]); e != nil {
		panic(e)
	}
	token := hex.EncodeToString(b[:])
	s.Put(ctx, "csrf_token", token)
	return token
}

// CSRFFailureMessage is the plain-text body of the 403 response CSRF writes
// when validation fails. errorpages uses it to show its CSRF page.
const CSRFFailureMessage = "CSRF validation failed"

// MultipartCSRFWindow is how many leading bytes of a multipart/form-data body
// CSRF reads to find the csrf_token field. The field must come before every
// file part and within this window; put the hidden token first in the form.
const MultipartCSRFWindow = 64 << 10

// CSRF must be inside LoadAndSave and outside handlers. Token-bearing pages must
// not be stored by shared caches. It intentionally does not exempt JSON writes.
//
// In addition to validating the session token (from X-CSRF-Token, a URL-encoded
// csrf_token field, or a peeked multipart/form-data csrf_token field within
// MultipartCSRFWindow bytes), CSRF verifies browser Origin and Sec-Fetch-Site
// headers when present so cross-origin or sandboxed-iframe submissions fail
// closed. Cross-origin trusted origins configured in
// SessionOptions.CSRFTrustedOrigins apply automatically; use CSRFWithOptions to
// override them or customize failure/exemption handling.
func (s *Sessions) CSRF(next http.Handler) http.Handler {
	return s.CSRFWithOptions(CSRFOptions{})(next)
}

// CSRFWithOptions returns a CSRF middleware configured with opts (such as
// TrustedOrigins, a custom FailureHandler, or an explicit Exempt predicate).
// When opts.TrustedOrigins is nil, the origins configured in
// SessionOptions.CSRFTrustedOrigins apply; pass a non-nil slice (including
// []string{}) to override the session defaults for this middleware.
func (s *Sessions) CSRFWithOptions(opts CSRFOptions) func(http.Handler) http.Handler {
	var trusted []compiledOrigin
	if opts.TrustedOrigins == nil {
		trusted = s.defaultTrustedOrigins
	} else {
		trusted = compileTrustedOrigins(opts.TrustedOrigins)
	}
	fail := opts.FailureHandler
	if fail == nil {
		fail = func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, CSRFFailureMessage, http.StatusForbidden)
		}
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			switch r.Method {
			case "GET", "HEAD", "OPTIONS":
				next.ServeHTTP(w, r)
				return
			}
			if opts.Exempt != nil && opts.Exempt(r) {
				next.ServeHTTP(w, r)
				return
			}
			if !verifyOriginAndFetchSite(r, trusted) {
				fail(w, r)
				return
			}
			expected := s.GetString(r.Context(), "csrf_token")
			provided := r.Header.Get("X-CSRF-Token")
			if provided == "" {
				var e error
				if provided, e = formToken(r); e != nil {
					http.Error(w, "Invalid form", 400)
					return
				}
			}
			if len(expected) != 64 || len(provided) != 64 || subtle.ConstantTimeCompare([]byte(expected), []byte(provided)) != 1 {
				fail(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// formToken reads the csrf_token form field. URL-encoded bodies are parsed
// with ParseForm; multipart bodies are peeked, not consumed. A form already
// parsed by outer middleware, such as upload.Middleware, is used as is.
func formToken(r *http.Request) (string, error) {
	media, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if media != "multipart/form-data" {
		if e := r.ParseForm(); e != nil {
			return "", e
		}
		return r.PostForm.Get("csrf_token"), nil
	}
	if v := r.PostForm.Get("csrf_token"); v != "" {
		return v, nil
	}
	if r.MultipartForm != nil || params["boundary"] == "" {
		return "", nil
	}
	const initialMultipartPeek = 4 << 10
	boundary := params["boundary"]
	head, e := bodylimit.PeekReader(r, initialMultipartPeek)
	if e != nil {
		return "", e
	}
	if token, done := scanMultipartCSRFToken(head, boundary); done {
		return token, nil
	}
	if head.Size() < initialMultipartPeek {
		// Entire body (or body limit) was already read in the initial window.
		return "", nil
	}
	head, e = bodylimit.PeekReader(r, MultipartCSRFWindow)
	if e != nil {
		return "", e
	}
	token, _ := scanMultipartCSRFToken(head, boundary)
	return token, nil
}

// scanMultipartCSRFToken searches head for a csrf_token field before any file
// part. done is true when a definitive answer was reached (token found, file
// part encountered, or clean EOF).
func scanMultipartCSRFToken(head io.Reader, boundary string) (token string, done bool) {
	reader := multipart.NewReader(head, boundary)
	for {
		part, err := reader.NextPart()
		if err != nil {
			if err == io.EOF {
				return "", true
			}
			// Truncated or malformed in this window: caller may retry with a wider window.
			return "", false
		}
		if part.FileName() != "" {
			return "", true
		}
		if part.FormName() != "csrf_token" {
			continue
		}
		var buf [65]byte
		n := 0
		for n < len(buf) {
			m, rerr := part.Read(buf[n:])
			n += m
			if rerr == io.EOF {
				return string(buf[:n]), true
			}
			if rerr != nil {
				return "", false
			}
		}
		return string(buf[:n]), true
	}
}

func (s *Sessions) RequireLogin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.UserID(r.Context()) == 0 {
			http.Error(w, "Unauthorized", 401)
			return
		}
		next.ServeHTTP(w, r)
	})
}
func HashPassword(password string) (string, error) {
	if len(password) < 12 || len(password) > 72 {
		return "", fmt.Errorf("password must contain 12 to 72 bytes")
	}
	b, e := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	return string(b), e
}
func CheckPassword(hash, password string) bool {
	if len(password) > 72 {
		return false
	}
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
}

type httpsKey struct{}

// MarkHTTPS records that r arrived over HTTPS through a trusted proxy. The
// application calls it; handlers read the result with IsHTTPS.
func MarkHTTPS(r *http.Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), httpsKey{}, true))
}

// IsHTTPS reports whether r arrived over TLS directly or through a trusted
// proxy that forwarded X-Forwarded-Proto: https. It never trusts the request
// line or headers from untrusted clients.
func IsHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	v, _ := r.Context().Value(httpsKey{}).(bool)
	return v
}

package accounts

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/cicadalabsmv/cicadel/pkg/security"
)

const browserTokenKey = "accounts_token"

// Browser binds account revocation and disabled-user checks to server-side SCS
// sessions. Install Middleware outside routes; it owns LoadAndSave and CSRF.
type Browser struct {
	service  *Service
	sessions *security.Sessions
	// providers are the OIDC providers HTMLApp configured, in button order.
	providers []*oidcClient
}

func (s *Service) Browser(sessions *security.Sessions) (*Browser, error) {
	if sessions == nil || sessions.SessionManager == nil {
		return nil, fmt.Errorf("accounts browser requires sessions")
	}
	return &Browser{service: s, sessions: sessions}, nil
}

// Middleware loads the session, enforces CSRF on unsafe methods and resolves
// the signed-in user. Install it once, outside every route that needs a user.
//
// CSRF protection is scoped to the routes this middleware wraps; it is not
// project-wide. HTMLApp applies it to the account pages and the generated
// project passes it to the admin site. Routes of other apps are checked only
// when that app lists Middleware in its cicadel.App.Middleware:
//
//	cicadel.App{Name: "notes", Middleware: []cicadel.Middleware{browser.Middleware}, Routes: routes}
//
// Every method except GET, HEAD and OPTIONS then needs the session's token in
// a csrf_token form field or the X-CSRF-Token header (security.Sessions.CSRF);
// a missing or wrong token answers 403. To leave routes unchecked, keep them
// in an app without this middleware. Do not wrap bearer-token API routes: use
// Service.APIBearer, and APICookie for cookie clients, which applies the same
// CSRF check to cookie requests only.
func (b *Browser) Middleware(next http.Handler) http.Handler {
	resolve := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(withPermissionCache(r.Context()))
		raw := b.sessions.GetString(r.Context(), browserTokenKey)
		if raw != "" {
			u, err := b.service.Current(r.Context(), raw)
			if err != nil {
				if !errors.Is(err, ErrCredentials) {
					http.Error(w, "Authentication unavailable", 503)
					return
				}
				if err := b.sessions.Logout(r.Context()); err != nil {
					http.Error(w, "Internal Server Error", 500)
					return
				}
			} else {
				ctx := context.WithValue(r.Context(), userKey{}, u)
				if actorRaw := b.sessions.GetString(ctx, browserActorKey); actorRaw != "" {
					// An impersonation session: the superuser's own session
					// must stay valid too, or the browser is signed out.
					actor, err := b.service.Current(ctx, actorRaw)
					if err != nil {
						if !errors.Is(err, ErrCredentials) {
							http.Error(w, "Authentication unavailable", 503)
							return
						}
						if err := b.Logout(ctx); err != nil {
							http.Error(w, "Internal Server Error", 500)
							return
						}
						next.ServeHTTP(w, r)
						return
					}
					ctx = context.WithValue(ctx, actorKey{}, actor)
				}
				r = r.WithContext(ctx)
			}
		}
		next.ServeHTTP(w, r)
	})
	// Request bodies keep the application's limit (settings.MaxBodyBytes,
	// or a route's bodylimit.Limit or upload limit); the account pages bound
	// their own forms more tightly.
	return b.sessions.LoadAndSave(b.sessions.CSRF(resolve))
}

// Login rotates the cookie session and CSRF token, and retains the account token
// only in the server-side store. No bearer token is exposed to browser code.
func (b *Browser) Login(ctx context.Context, username, password string) error {
	raw, userID, err := b.service.loginAndEmit(ctx, username, password)
	if err != nil {
		return err
	}
	return b.establishUser(ctx, raw, userID)
}

func (b *Browser) Logout(ctx context.Context) error {
	// During an impersonation, signing out ends it and the superuser's own
	// session as well.
	for _, key := range []string{browserTokenKey, browserActorKey} {
		if raw := b.sessions.GetString(ctx, key); raw != "" {
			if err := b.service.Logout(ctx, raw); err != nil {
				return err
			}
		}
	}
	return b.sessions.Logout(ctx)
}

// ChangePassword keeps this browser signed in and revokes the user's other
// sessions. An impersonation session cannot change the subject's password.
func (b *Browser) ChangePassword(ctx context.Context, old, password string) error {
	if b.sessions.GetString(ctx, browserActorKey) != "" {
		return ErrForbidden
	}
	raw := b.sessions.GetString(ctx, browserTokenKey)
	if raw == "" {
		return ErrCredentials
	}
	return b.service.ChangePasswordKeepingSession(ctx, raw, old, password)
}

// Rotate replaces both the browser cookie and its account token while keeping
// the signed-in identity. Application code can call this after a local
// privilege change. The old cookie and bearer token cease to work.
func (b *Browser) Rotate(ctx context.Context) error {
	if b.sessions.GetString(ctx, browserActorKey) != "" {
		return ErrForbidden
	}
	raw := b.sessions.GetString(ctx, browserTokenKey)
	if raw == "" {
		return ErrCredentials
	}
	next, u, err := b.service.rotate(ctx, raw)
	if err != nil {
		return err
	}
	if err := b.sessions.Login(ctx, u.ID); err != nil {
		_ = b.service.discard(ctx, next)
		return err
	}
	b.sessions.Put(ctx, browserTokenKey, next)
	return nil
}

func (b *Browser) CSRFToken(ctx context.Context) string { return b.sessions.CSRFToken(ctx) }

// RequireLogin answers anonymous requests with 401. Use it for JSON and other
// non-browser routes; browser pages use LoginRequired, which redirects.
func (b *Browser) RequireLogin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := UserFromContext(r.Context()); !ok {
			http.Error(w, "Unauthorized", 401)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// LoginRequired returns middleware that sends anonymous visitors to loginURL,
// like Django's login_required. loginURL is a local path such as
// "/accounts/login"; LoginRequired panics when it is not.
//
//   - GET and HEAD requests are redirected (303) to loginURL?next=<path>, and
//     the accounts sign-in page returns there after a successful sign-in.
//   - Other methods are redirected to loginURL without next, so signing in
//     never repeats an unsafe action.
//   - htmx requests receive 200 with HX-Redirect, so the whole page
//     navigates instead of swapping the login page into a fragment. next is
//     the page the request came from (HX-Current-URL) when it is on the same
//     host.
//
// next only ever holds a local path; the sign-in page ignores any other value.
func (b *Browser) LoginRequired(loginURL string) func(http.Handler) http.Handler {
	if !localPath(loginURL) {
		panic(fmt.Sprintf("accounts: login URL %q must be a local path", loginURL))
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, ok := UserFromContext(r.Context()); ok {
				next.ServeHTTP(w, r)
				return
			}
			w.Header().Add("Vary", "HX-Request")
			w.Header().Set("Cache-Control", "no-store")
			if r.Header.Get("HX-Request") == "true" {
				target := ""
				if current, err := url.Parse(r.Header.Get("HX-Current-URL")); err == nil && current.Host != "" && current.Host == r.Host {
					target = current.RequestURI()
				} else if r.Method == http.MethodGet {
					target = r.URL.RequestURI()
				}
				w.Header().Set("HX-Redirect", loginURLWithNext(loginURL, target))
				w.WriteHeader(http.StatusOK)
				return
			}
			target := ""
			if r.Method == http.MethodGet || r.Method == http.MethodHead {
				target = r.URL.RequestURI()
			}
			http.Redirect(w, r, loginURLWithNext(loginURL, target), http.StatusSeeOther)
		})
	}
}

// UserPassesTest applies a typed account predicate to a browser route. A
// rejected user is redirected using the same safe next-URL rules as LoginRequired.
func (b *Browser) UserPassesTest(loginURL string, test func(User) bool) func(http.Handler) http.Handler {
	if test == nil {
		panic("accounts: nil user predicate")
	}
	guard := b.LoginRequired(loginURL)
	return func(next http.Handler) http.Handler {
		redirect := guard(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if u, ok := UserFromContext(r.Context()); ok && test(u) {
				next.ServeHTTP(w, r)
				return
			}
			redirect.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), userKey{}, User{})))
		})
	}
}

// loginURLWithNext adds next to loginURL when next is a local path other
// than "/".
func loginURLWithNext(loginURL, next string) string {
	if next == "" || next == "/" || !localPath(next) {
		return loginURL
	}
	u, err := url.Parse(loginURL)
	if err != nil {
		return loginURL
	}
	q := u.Query()
	q.Set("next", next)
	u.RawQuery = q.Encode()
	return u.String()
}

// localPath reports whether target is a local absolute path: one leading
// slash, no scheme, host, backslash, whitespace or control character
// (browsers strip tabs and newlines, so "/\t/evil.test" would become
// "//evil.test").
func localPath(target string) bool {
	if !utf8.ValidString(target) || !strings.HasPrefix(target, "/") || strings.HasPrefix(target, "//") {
		return false
	}
	for _, c := range target {
		if c == '\\' || unicode.IsSpace(c) || unicode.IsControl(c) {
			return false
		}
	}
	u, err := url.Parse(target)
	return err == nil && !u.IsAbs() && u.Host == "" && u.User == nil
}

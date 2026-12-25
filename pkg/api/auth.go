package api

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
)

// Identity is a verified principal. Permission checks belong to its source
// package; api has no dependency on an accounts implementation.
type Identity struct {
	User       int64
	Token      string
	Scopes     []string
	Permission func(context.Context, string) (bool, error)
	// Context, when non-nil, enriches the request context after authentication,
	// route permission, and scope checks succeed (for example, attaching a
	// resolved accounts.User for accounts.UserFromContext).
	Context func(context.Context) context.Context
}
type identityKey struct{}

func FromContext(ctx context.Context) (*Identity, bool) {
	v, ok := ctx.Value(identityKey{}).(*Identity)
	return v, ok && v != nil
}

// ContextIdentity supplies stable IDs to the existing throttling contract.
type ContextIdentity struct{}

func (ContextIdentity) UserID(r *http.Request) (string, bool) {
	v, ok := FromContext(r.Context())
	if !ok || v.User == 0 {
		return "", false
	}
	return strconv.FormatInt(v.User, 10), true
}
func (ContextIdentity) TokenID(r *http.Request) (string, bool) {
	v, ok := FromContext(r.Context())
	if !ok || v.Token == "" {
		return "", false
	}
	return v.Token, true
}

// Authenticator returns (nil,nil) when the credential is not its kind. A
// presented but invalid credential returns an error and stops the chain.
type Authenticator struct {
	Scheme       string
	Challenge    string
	Authenticate func(*http.Request) (*Identity, error)
	// Protect runs only for credentials accepted by this authenticator. Cookie
	// authenticators use the framework CSRF middleware here.
	Protect func(http.Handler) http.Handler
}

func authorized(h http.Handler, meta Route, auth []Authenticator) http.Handler {
	if meta.Public {
		return h
	}
	choices := auth
	if meta.Authenticators != nil {
		choices = meta.Authenticators
	}
	choices = append([]Authenticator(nil), choices...)
	challenge := "Bearer"
	for _, a := range choices {
		if a.Challenge != "" {
			challenge = a.Challenge
			break
		}
	}
	required := meta.Scopes
	if len(required) == 0 && meta.Permission != "" {
		required = []string{meta.Permission}
	}
	baseNext := h
	if meta.ObjectAuthorize != nil {
		objAuth := meta.ObjectAuthorize
		baseNext = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ok, e := objAuth(r)
			if e != nil {
				_ = WriteError(w, e)
				return
			}
			if !ok {
				_ = Fail(w, 404, "not_found", "Not found", nil)
				return
			}
			h.ServeHTTP(w, r)
		})
	}
	protectedHandlers := make([]http.Handler, len(choices))
	for i, a := range choices {
		if a.Protect != nil {
			protectedHandlers[i] = a.Protect(baseNext)
		} else {
			protectedHandlers[i] = baseNext
		}
	}
	perm := meta.Permission

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for i, a := range choices {
			id, err := a.Authenticate(r)
			if err != nil {
				w.Header().Set("WWW-Authenticate", challenge)
				_ = Fail(w, 401, "unauthorized", "Invalid credentials", nil)
				return
			}
			if id == nil {
				continue
			}
			if id.User == 0 || id.Permission == nil {
				slog.DebugContext(r.Context(), "api authorization denied",
					"reason", "missing_permission",
					"method", r.Method,
					"path", r.URL.Path,
					"user_id", id.User,
					"token_id", id.Token,
					"permission", perm,
				)
				_ = Fail(w, 403, "forbidden", "Access denied", nil)
				return
			}
			allowed, err := id.Permission(r.Context(), perm)
			if err != nil {
				_ = WriteError(w, err)
				return
			}
			if !allowed {
				slog.DebugContext(r.Context(), "api authorization denied",
					"reason", "missing_permission",
					"method", r.Method,
					"path", r.URL.Path,
					"user_id", id.User,
					"token_id", id.Token,
					"permission", perm,
				)
				_ = Fail(w, 403, "forbidden", "Access denied", nil)
				return
			}
			if !hasScopes(id.Scopes, required) {
				slog.DebugContext(r.Context(), "api authorization denied",
					"reason", "missing_scope",
					"method", r.Method,
					"path", r.URL.Path,
					"user_id", id.User,
					"token_id", id.Token,
					"permission", perm,
					"required_scopes", required,
					"granted_scopes", id.Scopes,
				)
				_ = Fail(w, 403, "forbidden", "Access denied", nil)
				return
			}
			ctx := context.WithValue(r.Context(), identityKey{}, id)
			if id.Context != nil {
				if enriched := id.Context(ctx); enriched != nil {
					ctx = enriched
				}
			}
			r = r.WithContext(ctx)
			protectedHandlers[i].ServeHTTP(w, r)
			return
		}
		w.Header().Set("WWW-Authenticate", challenge)
		_ = Fail(w, 401, "unauthorized", "Authentication required", nil)
	})
}
func hasScopes(granted, required []string) bool {
	if len(required) == 0 {
		return true
	}
	if granted == nil {
		return true
	}
	for _, want := range required {
		found := false
		for _, have := range granted {
			if have == want || have == "*" || strings.HasSuffix(have, ".*") && strings.HasPrefix(want, strings.TrimSuffix(have, "*")) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

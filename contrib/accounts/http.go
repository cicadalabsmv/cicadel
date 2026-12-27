package accounts

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strings"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/middleware/ratelimit"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

type userKey struct{}

// UserFromContext returns the authenticated user resolved by Service.Middleware,
// Browser.Middleware, Service.APIBearer, or Browser.APICookie.
func UserFromContext(ctx context.Context) (User, bool) {
	u, ok := ctx.Value(userKey{}).(User)
	return u, ok && u.IsAuthenticated()
}

// CurrentUser returns an anonymous zero User when no account is signed in.
// It can be passed directly as a typed component prop.
func CurrentUser(ctx context.Context) User {
	u, _ := UserFromContext(ctx)
	return u
}

// Middleware uses explicit bearer tokens, never ambient cookies. Hosts using
// cookies must separately configure CSRF protection before adapting requests.
func (s *Service) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(withPermissionCache(r.Context()))
		raw := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if raw != "" && raw != r.Header.Get("Authorization") {
			u, err := s.Current(r.Context(), raw)
			if err != nil {
				http.Error(w, "Unauthorized", 401)
				return
			}
			r = r.WithContext(context.WithValue(r.Context(), userKey{}, u))
		}
		next.ServeHTTP(w, r)
	})
}

// HTTPApp exposes JSON actions below prefix. Tokens are returned to the client
// for explicit bearer authorization; these endpoints do not create cookies.
func (s *Service) HTTPApp(prefix string) cicadel.App {
	a := s.App()
	prefix = strings.TrimSuffix(prefix, "/")
	for _, action := range []string{"login", "logout", "change-password", "request-recovery", "reset-password", "revoke"} {
		route := urls.Path("POST", prefix+"/"+action, "accounts:"+action, s.action(action))
		if action == "login" || action == "request-recovery" || action == "reset-password" {
			route = urls.LoginNotRequired(route)
		}
		a.Routes = append(a.Routes, route)
	}
	a.Routes = append(a.Routes, s.APITokenRoutes(prefix)...)
	a.Routes = append(a.Routes, urls.Path("GET", prefix+"/sessions", "accounts:sessions", s.sessionAction))
	a.Routes = append(a.Routes, urls.Path("POST", prefix+"/revoke-session", "accounts:revoke-session", s.action("revoke-session")))
	if s.options.RegistrationEnabled {
		for _, action := range []string{"register", "verify", "resend-verification"} {
			a.Routes = append(a.Routes, urls.LoginNotRequired(urls.Path("POST", prefix+"/"+action, "accounts:"+action, s.action(action))))
		}
	}
	if s.options.VerificationSigner != nil && s.options.DeliverEmailChange != nil && s.options.NotifyOldEmail != nil {
		for _, action := range []string{"change-email", "confirm-email"} {
			route := urls.Path("POST", prefix+"/"+action, "accounts:"+action, s.action(action))
			if action == "confirm-email" {
				route = urls.LoginNotRequired(route)
			}
			a.Routes = append(a.Routes, route)
		}
	}
	return a
}

func (s *Service) sessionAction(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		http.Error(w, "Unauthorized", 401)
		return
	}
	u, err := s.Current(r.Context(), raw)
	if err != nil {
		http.Error(w, "Unauthorized", 401)
		return
	}
	sessions, err := s.Sessions(r.Context(), u.ID, raw)
	if err != nil {
		http.Error(w, "Sessions unavailable", 503)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(sessions)
}

func passwordUnavailable(w http.ResponseWriter, err error) bool {
	if !errors.Is(err, errPasswordAdmission) {
		return false
	}
	w.Header().Set("Retry-After", "1")
	http.Error(w, "Password service unavailable", http.StatusServiceUnavailable)
	return true
}

func (s *Service) action(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		media, _, mediaErr := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if mediaErr != nil || media != "application/json" {
			http.Error(w, "JSON required", 415)
			return
		}
		var input struct{ Username, Email, Password, OldPassword, Token, SessionID string }
		d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
		d.DisallowUnknownFields()
		if err := d.Decode(&input); err != nil {
			http.Error(w, "Invalid request", 400)
			return
		}
		if d.Decode(new(any)) != io.EOF {
			http.Error(w, "Invalid request", 400)
			return
		}
		var limiter *ratelimit.Limiter
		identifier := input.Email
		switch action {
		case "login":
			limiter = s.options.AttemptLimits.Login
			identifier = input.Username
		case "request-recovery":
			limiter = s.options.AttemptLimits.Recovery
			identifier = input.Username
		case "register", "resend-verification":
			limiter = s.options.AttemptLimits.Registration
		}
		if limiter != nil && !allowAttempt(w, r, limiter, identifier) {
			return
		}
		var err error
		switch action {
		case "register":
			if !s.options.RegistrationEnabled {
				http.NotFound(w, r)
				return
			}
			if _, e := verifiedAddress(input.Email); e != nil {
				http.Error(w, "Invalid email", 422)
				return
			}
			if e := s.validatePassword(r.Context(), input.Password, User{Username: input.Email, Email: input.Email}); e != nil {
				http.Error(w, e.Error(), 422)
				return
			}
			if e := s.Register(r.Context(), input.Email, input.Password); e != nil {
				if passwordUnavailable(w, e) {
					return
				}
				slog.Error("accounts registration failed")
			}
			w.WriteHeader(http.StatusNoContent)
			return
		case "resend-verification":
			if !s.options.RegistrationEnabled {
				http.NotFound(w, r)
				return
			}
			if e := s.ResendVerification(r.Context(), input.Email); e != nil {
				slog.Error("accounts verification resend failed")
			}
			w.WriteHeader(http.StatusNoContent)
			return
		case "verify":
			if !s.options.RegistrationEnabled {
				http.NotFound(w, r)
				return
			}
			err = s.VerifyEmail(r.Context(), input.Token, input.Password)
		case "confirm-email":
			err = s.ConfirmEmailChange(r.Context(), input.Token)
		case "login":
			var raw string
			raw, err = s.Login(r.Context(), input.Username, input.Password)
			if err == nil {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]string{"token": raw})
				return
			}
		case "request-recovery":
			if s.options.DeliverRecovery == nil {
				http.Error(w, "Recovery unavailable", 503)
				return
			}
			if e := s.RequestRecovery(r.Context(), input.Username); e != nil {
				slog.Error("accounts recovery request failed")
			}
			// Uniform response prevents delivery failures revealing account existence.
			w.WriteHeader(http.StatusNoContent)
			return
		case "reset-password":
			err = s.ResetPassword(r.Context(), input.Token, input.Password)
		default:
			raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
			if !ok {
				http.Error(w, "Unauthorized", 401)
				return
			}
			// Only logout accepts an impersonation session; every other
			// bearer action acts on the subject's credentials or sessions.
			resolve := s.ownSession
			if action == "logout" {
				resolve = s.Current
			}
			u, e := resolve(r.Context(), raw)
			if errors.Is(e, ErrForbidden) {
				http.Error(w, "Forbidden", 403)
				return
			}
			if e != nil {
				http.Error(w, "Unauthorized", 401)
				return
			}
			switch action {
			case "logout":
				err = s.Logout(r.Context(), raw)
			case "revoke":
				err = s.Revoke(r.Context(), u.ID)
			case "change-password":
				err = s.ChangePasswordKeepingSession(r.Context(), raw, input.OldPassword, input.Password)
			case "revoke-session":
				err = s.RevokeSession(r.Context(), u.ID, input.SessionID)
			case "change-email":
				err = s.RequestEmailChange(r.Context(), raw, input.Email)
			}
		}
		if passwordUnavailable(w, err) {
			return
		}
		if err != nil {
			http.Error(w, "Request failed", 400)
			return
		}
		w.WriteHeader(204)
	}
}

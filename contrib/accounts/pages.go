package accounts

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"strings"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/contrib/accounts/accountui"
	"github.com/cicadalabsmv/cicadel/pkg/observability"
	"github.com/cicadalabsmv/cicadel/pkg/middleware/ratelimit"
	"github.com/cicadalabsmv/cicadel/pkg/static"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

// Pages configures default HTML account screens. Registration routes are added
// when the service's RegistrationEnabled setting is true.
type Pages struct {
	Prefix, Brand string
	// Page replaces the default typed account page while retaining its Props and Slots contract.
	Page ui.Definition[accountui.Props, accountui.Slots]
	// PostLoginURL is the safe local fallback when no next path was supplied.
	PostLoginURL string
	Logger       *slog.Logger
	// PublicURL is the site's origin, such as "https://example.com", used to
	// build each OIDC provider's redirect URI:
	// PublicURL + Prefix + "/oidc/<name>/callback". It is required when a
	// provider is configured; http is accepted only for localhost.
	PublicURL string
	// Providers adds OpenID Connect sign-in providers. Google is added
	// automatically when Options.GoogleClientID and GoogleClientSecret are
	// set.
	Providers []OIDCProvider
}

// HTMLApp owns cookie/CSRF middleware for its routes. Other app routes can use
// Browser.Middleware and Browser.RequireLogin explicitly. Do not wrap these
// account routes a second time with Browser.Middleware.
func (b *Browser) HTMLApp(options Pages) (cicadel.App, error) {
	prefix := options.Prefix
	if prefix == "" {
		prefix = "/accounts"
	}
	prefix = strings.TrimSuffix(prefix, "/")
	if options.PostLoginURL != "" && !localPath(options.PostLoginURL) {
		return cicadel.App{}, fmt.Errorf("accounts post-login URL must be a local absolute path")
	}
	parsed, err := url.Parse(prefix)
	if err != nil || parsed.Path != prefix || path.Clean(prefix) != prefix || prefix == "" || !strings.HasPrefix(prefix, "/") || strings.HasPrefix(prefix, "//") || strings.ContainsAny(prefix, "\\{}?#\r\n\t ") {
		return cicadel.App{}, fmt.Errorf("accounts pages prefix must be a local absolute path")
	}
	providers := options.Providers
	if o := b.service.options; o.GoogleClientID != "" {
		providers = append([]OIDCProvider{Google(o.GoogleClientID, o.GoogleClientSecret)}, providers...)
	}
	clients := map[string]*oidcClient{}
	var order []*oidcClient
	if len(providers) != 0 {
		if b.sessions.Cookie.SameSite == http.SameSiteStrictMode {
			return cicadel.App{}, fmt.Errorf("accounts: OIDC sign-in requires session cookies with SameSite=Lax or SameSite=None because browsers withhold SameSite=Strict cookies on cross-site OIDC callbacks")
		}
		origin, err := webOrigin(options.PublicURL, false)
		if err != nil {
			return cicadel.App{}, fmt.Errorf("accounts pages PublicURL %w", err)
		}
		for _, provider := range providers {
			if err := provider.validate(); err != nil {
				return cicadel.App{}, err
			}
			if clients[provider.Name] != nil {
				return cicadel.App{}, fmt.Errorf("accounts: OIDC provider %q is configured twice", provider.Name)
			}
			c := newOIDCClient(provider, origin+prefix+"/oidc/"+provider.Name+"/callback")
			clients[provider.Name] = c
			order = append(order, c)
		}
	}
	b.providers = order
	app := b.service.App()
	// Account forms are small; bound them before CSRF parses the body.
	app.Middleware = []cicadel.Middleware{limitAccountForms, b.Middleware, refuseWhileImpersonating(prefix)}
	page := options.Page
	if page.Body == nil {
		page = accountui.Page
	}
	app.Components = []ui.Export{page.Export(1)}
	app.ComponentAssets = []string{accountui.Stylesheet}
	addPageRoute := func(method, routePath, name, action string, loginNotRequired bool) {
		route := urls.Path(method, routePath, name, b.page(options, prefix, action))
		if loginNotRequired {
			route = urls.LoginNotRequired(route)
		}
		app.Routes = append(app.Routes, route)
	}
	for _, action := range []string{"login", "recover", "reset", "change-password", "logout", "revoke", "revoke-session", "account"} {
		path := prefix + "/" + action
		if action == "account" {
			path = prefix
		}
		anonymous := action == "login" || action == "recover" || action == "reset"
		if action != "logout" && action != "revoke" && action != "revoke-session" {
			addPageRoute("GET", path, "accounts:"+action, action, anonymous)
		}
		if action != "account" {
			addPageRoute("POST", path, "accounts:"+action+"-submit", action, anonymous)
		}
	}
	if b.service.options.RegistrationEnabled {
		for _, action := range []string{"register", "verify", "resend-verification"} {
			addPageRoute("GET", prefix+"/"+action, "accounts:"+action, action, true)
			addPageRoute("POST", prefix+"/"+action, "accounts:"+action+"-submit", action, true)
		}
	}
	if b.service.options.VerificationSigner != nil && b.service.options.DeliverEmailChange != nil && b.service.options.NotifyOldEmail != nil {
		for _, action := range []string{"change-email", "confirm-email"} {
			anonymous := action == "confirm-email"
			addPageRoute("GET", prefix+"/"+action, "accounts:"+action, action, anonymous)
			addPageRoute("POST", prefix+"/"+action, "accounts:"+action+"-submit", action, anonymous)
		}
	}
	app.Routes = append(app.Routes, urls.Path("GET", prefix+"/api-tokens", "accounts:api-tokens-page", b.apiTokenPage(options, prefix)), urls.Path("POST", prefix+"/api-tokens", "accounts:api-tokens-create", b.apiTokenPage(options, prefix)), urls.Path("POST", prefix+"/api-tokens/revoke", "accounts:api-tokens-revoke", b.apiTokenPage(options, prefix)))
	app.Routes = append(app.Routes, urls.Path("POST", prefix+"/impersonate/stop", "accounts:impersonate-stop", b.stopImpersonating(options, prefix)))
	if len(order) != 0 {
		app.Routes = append(app.Routes,
			urls.LoginNotRequired(urls.Path("POST", prefix+"/oidc/{provider}", "accounts:oidc-start", b.oidcStart(options, prefix, clients))),
			urls.LoginNotRequired(urls.Path("GET", prefix+"/oidc/{provider}/go", "accounts:oidc-handoff", b.oidcHandoff(options, prefix, clients))),
			urls.LoginNotRequired(urls.Path("GET", prefix+"/oidc/{provider}/callback", "accounts:oidc-callback", b.oidcCallback(options, prefix, clients))),
			urls.Path("POST", prefix+"/oidc/{provider}/unlink", "accounts:oidc-unlink", b.oidcUnlink(options, prefix, clients)),
		)
	}
	return app, nil
}

// styleSource allows the stylesheet's origin when static files use a CDN.
func styleSource(stylesheet string) string {
	parsed, err := url.Parse(stylesheet)
	if err != nil || parsed.Host == "" {
		return "'self'"
	}
	return "'self' " + parsed.Scheme + "://" + parsed.Host
}

func accountPageCSP(stylesheet string) string {
	src := styleSource(stylesheet)
	return "default-src 'none'; style-src " + src + "; img-src " + src + "; font-src " + src + "; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"
}

func (b *Browser) page(options Pages, prefix, action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// same-origin blocks cross-origin Referer leakage (e.g. reset/verify tokens)
		// while letting browsers send the concrete same-origin Origin header instead
		// of "Origin: null" on same-origin POST form submissions.
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("Cache-Control", "no-store")
		stylesheet, err := static.URL(r.Context(), "accounts", accountui.Stylesheet)
		if err != nil {
			observability.Logger(r.Context(), options.Logger).Error("account stylesheet unavailable", "error", err)
			http.Error(w, "Account pages unavailable", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Security-Policy", accountPageCSP(stylesheet))
		p := accountui.Props{Brand: options.Brand, Stylesheet: stylesheet, Action: prefix + "/" + action, CSRF: b.CSRFToken(r.Context())}
		status := http.StatusOK
		if failure, ok := r.Context().Value(pageErrorKey{}).(pageError); ok && action == "login" {
			p.Error, status = failure.message, failure.status
		}
		user, authenticated := UserFromContext(r.Context())
		if action == "account" || action == "change-password" || action == "change-email" || action == "logout" || action == "revoke" || action == "revoke-session" {
			if !authenticated {
				target := prefix + "/login"
				if r.Method == http.MethodGet {
					target = loginURLWithNext(target, r.URL.RequestURI())
				}
				http.Redirect(w, r, target, http.StatusSeeOther)
				return
			}
			p.Username = user.Username
		}
		password := func(name, label, autocomplete string) accountui.Field {
			return accountui.Field{Name: name, Label: label, Type: "password", Autocomplete: autocomplete, Required: true}
		}
		switch action {
		case "account":
			p.RevokeAction = prefix + "/revoke"
			p.Title = "Account"
			p.Action = prefix + "/logout"
			p.Submit = "Sign out"
			p.Links = []accountui.Link{{Label: "Change password", URL: prefix + "/change-password"}, {Label: "API tokens", URL: prefix + "/api-tokens"}}
			if b.service.options.VerificationSigner != nil && b.service.options.DeliverEmailChange != nil && b.service.options.NotifyOldEmail != nil {
				p.Links = append(p.Links, accountui.Link{Label: "Change email", URL: prefix + "/change-email"})
			}
			sessions, err := b.service.Sessions(r.Context(), user.ID, b.sessions.GetString(r.Context(), browserTokenKey))
			if err != nil {
				http.Error(w, "Sessions unavailable", 503)
				return
			}
			for _, session := range sessions {
				label := "Sign out session from " + session.LastSeen.Format("2006-01-02 15:04 UTC")
				if session.Current {
					label = "Sign out this session"
				}
				p.Actions = append(p.Actions, accountui.Action{Label: label, URL: prefix + "/revoke-session", Fields: []accountui.Field{{Name: "session_id", Value: session.ID}}})
			}
			if !user.HasUsablePassword() {
				p.Links = p.Links[1:]
			}
			if actor, ok := ImpersonatorFromContext(r.Context()); ok {
				p.Details = append(p.Details, actor.Username+" is signed in as "+user.Username)
				p.Actions = append(p.Actions, accountui.Action{Label: "Stop impersonating", URL: prefix + "/impersonate/stop"})
			}
			if len(b.providers) != 0 {
				linked, err := b.service.Identities(r.Context(), user.ID)
				if err != nil {
					observability.Logger(r.Context(), options.Logger).Error("account identities unavailable")
					http.Error(w, "Account unavailable", http.StatusServiceUnavailable)
					return
				}
				has := map[string]bool{}
				for _, id := range linked {
					has[id.Provider] = true
					label := id.Provider
					c := b.provider(id.Provider)
					if c != nil {
						label = strings.TrimPrefix(c.config.Label, "Continue with ")
					}
					detail := "Signs in with " + label
					if id.Email != "" {
						detail += " · " + id.Email
					}
					p.Details = append(p.Details, detail)
					// Only configured providers have an unlink route.
					if c != nil {
						p.Actions = append(p.Actions, accountui.Action{Label: "Disconnect " + label, URL: prefix + "/oidc/" + id.Provider + "/unlink", Fields: []accountui.Field{{Name: "subject", Value: id.Subject}}})
					}
				}
				for _, c := range b.providers {
					if !has[c.config.Name] {
						p.Actions = append(p.Actions, accountui.Action{Label: "Connect " + strings.TrimPrefix(c.config.Label, "Continue with "), URL: prefix + "/oidc/" + c.config.Name, Fields: []accountui.Field{{Name: "intent", Value: "link"}}})
					}
				}
			}
		case "login":
			p.Title = "Sign in"
			p.Submit = "Sign in"
			p.Fields = []accountui.Field{{Name: "username", Label: "Username", Type: "text", Autocomplete: "username", Required: true}, password("password", "Password", "current-password")}
			p.Links = []accountui.Link{{Label: "Forgot password?", URL: prefix + "/recover"}}
			if b.service.options.RegistrationEnabled {
				p.Links = append(p.Links, accountui.Link{Label: "Create account", URL: prefix + "/register"})
			}
			next := r.URL.Query().Get("next")
			if r.Method == http.MethodGet && localPath(next) {
				p.Fields = append(p.Fields, accountui.Field{Name: "next", Type: "hidden", Value: next})
			}
			for _, c := range b.providers {
				action := accountui.Action{Label: c.config.Label, URL: prefix + "/oidc/" + c.config.Name}
				if localPath(next) {
					action.Fields = []accountui.Field{{Name: "next", Value: next}}
				}
				p.Actions = append(p.Actions, action)
			}
		case "recover":
			p.Title = "Reset password"
			p.Submit = "Send reset instructions"
			p.Fields = []accountui.Field{{Name: "username", Label: "Username", Type: "text", Autocomplete: "username", Required: true}}
			p.Links = []accountui.Link{{Label: "Back to sign in", URL: prefix + "/login"}}
		case "register":
			p.Title, p.Submit = "Create account", "Send verification link"
			p.Fields = []accountui.Field{{Name: "email", Label: "Email", Type: "email", Autocomplete: "email", Required: true}, password("password", "Password", "new-password"), password("confirm_password", "Confirm password", "new-password")}
			p.Links = []accountui.Link{{Label: "Resend verification", URL: prefix + "/resend-verification"}, {Label: "Back to sign in", URL: prefix + "/login"}}
		case "resend-verification":
			p.Title, p.Submit = "Resend verification", "Send link"
			p.Fields = []accountui.Field{{Name: "email", Label: "Email", Type: "email", Autocomplete: "email", Required: true}}
		case "verify":
			p.Title, p.Submit = "Verify email", "Verify email"
			p.Fields = []accountui.Field{{Name: "token", Type: "hidden", Value: r.URL.Query().Get("token")}, password("password", "Password", "current-password")}
			p.Fields[1].Hint = "Enter the password you chose when you registered."
		case "change-email":
			p.Title, p.Submit = "Change email", "Send confirmation"
			p.Fields = []accountui.Field{{Name: "email", Label: "New email", Type: "email", Autocomplete: "email", Required: true}}
		case "confirm-email":
			p.Title, p.Submit = "Confirm email", "Confirm email"
			p.Fields = []accountui.Field{{Name: "token", Type: "hidden", Value: r.URL.Query().Get("token")}}
		case "reset":
			p.Title = "Set a new password"
			p.Submit = "Reset password"
			p.Fields = []accountui.Field{{Name: "token", Type: "hidden", Value: r.URL.Query().Get("token")}, password("password", "New password", "new-password"), password("confirm_password", "Confirm password", "new-password")}
			p.Fields[1].Hint = "Use a strong password."
			p.Links = []accountui.Link{{Label: "Back to sign in", URL: prefix + "/login"}}
		case "change-password":
			p.Title = "Change password"
			p.Submit = "Update password"
			p.Fields = []accountui.Field{password("old_password", "Current password", "current-password"), password("password", "New password", "new-password"), password("confirm_password", "Confirm password", "new-password")}
			p.Fields[1].Hint = "Updating signs out other sessions."
			p.Links = []accountui.Link{{Label: "Back to account", URL: prefix}}
		}
		if r.Method == http.MethodPost {
			if err := r.ParseForm(); err != nil {
				http.Error(w, "Invalid form", 400)
				return
			}
			value := func(name string) string { return r.PostForm.Get(name) }
			for _, values := range r.PostForm {
				if len(values) != 1 {
					http.Error(w, "Invalid form", 400)
					return
				}
			}
			var limiter *ratelimit.Limiter
			identifier := value("email")
			switch action {
			case "login":
				limiter = b.service.options.AttemptLimits.Login
				identifier = value("username")
			case "recover":
				limiter = b.service.options.AttemptLimits.Recovery
				identifier = value("username")
			case "register", "resend-verification":
				limiter = b.service.options.AttemptLimits.Registration
			}
			if limiter != nil && !allowAttempt(w, r, limiter, identifier) {
				return
			}
			var err error
			switch action {
			case "change-email":
				if err = b.service.RequestEmailChange(r.Context(), b.sessions.GetString(r.Context(), browserTokenKey), value("email")); err != nil {
					p.Error = "Unable to change email."
					p.Fields[0].Error = p.Error
					status = 422
				} else {
					p.Notice = "Confirmation sent to the new address."
					p.Action = ""
				}
			case "confirm-email":
				if err = b.service.ConfirmEmailChange(r.Context(), value("token")); err == nil {
					http.Redirect(w, r, prefix+"/login", 303)
					return
				}
				p.Error = "Confirmation link is invalid or expired."
				status = 422
			case "register":
				if _, e := verifiedAddress(value("email")); e != nil {
					p.Error = "Enter a valid email address."
					p.Fields[0].Error = p.Error
					status = 422
					break
				}
				if value("password") != value("confirm_password") {
					p.Error = "Passwords do not match."
					p.Fields[2].Error = p.Error
					status = 422
					break
				}
				if validation := b.service.validatePassword(r.Context(), value("password"), User{Username: value("email"), Email: value("email")}); validation != nil {
					p.Error = validation.Error()
					p.Fields[1].Error = p.Error
					status = 422
					break
				}
				if err = b.service.Register(r.Context(), value("email"), value("password")); err != nil {
					observability.Logger(r.Context(), options.Logger).Error("registration failed")
				}
				p.Notice = "If the address is eligible, a verification link will be sent."
				p.Action = ""
			case "resend-verification":
				if err = b.service.ResendVerification(r.Context(), value("email")); err != nil {
					observability.Logger(r.Context(), options.Logger).Error("verification resend failed")
				}
				p.Notice = "If the address is eligible, a verification link will be sent."
				p.Action = ""
			case "verify":
				if err = b.service.VerifyEmail(r.Context(), value("token"), value("password")); err == nil {
					http.Redirect(w, r, prefix+"/login", 303)
					return
				}
				p.Fields[0].Value = value("token")
				p.Error = "Verification link is invalid or expired, or the password does not match this registration."
				status = 422
			case "login":
				err = b.Login(r.Context(), value("username"), value("password"))
				if err == nil {
					target := prefix
					if options.PostLoginURL != "" {
						target = options.PostLoginURL
					}
					if next := value("next"); localPath(next) {
						target = next
					}
					http.Redirect(w, r, target, 303)
					return
				}
				p.Fields[0].Value = value("username")
				if next := value("next"); localPath(next) {
					p.Fields = append(p.Fields, accountui.Field{Name: "next", Type: "hidden", Value: next})
					for i := range p.Actions {
						p.Actions[i].Fields = []accountui.Field{{Name: "next", Value: next}}
					}
				}
				p.Error = "Unable to sign in. Check your username and password."
				p.Fields[0].Error = p.Error
				status = 422
			case "recover":
				if b.service.options.DeliverRecovery == nil {
					p.Error = "Password recovery is unavailable. Contact the application administrator."
					status = 503
					break
				}
				if err = b.service.RequestRecovery(r.Context(), value("username")); err != nil {
					observability.Logger(r.Context(), options.Logger).Error("account recovery delivery failed")
				}
				p.Notice = "If the account is eligible, reset instructions will be sent to its verified recovery address."
				p.Action = ""
			case "reset", "change-password":
				if action == "reset" {
					p.Fields[0].Value = value("token")
				}
				if value("password") != value("confirm_password") {
					p.Error = "Passwords do not match."
					p.Fields[len(p.Fields)-1].Error = p.Error
					status = 422
					break
				}
				if action == "reset" {
					err = b.service.ResetPassword(r.Context(), value("token"), value("password"))
				} else {
					err = b.ChangePassword(r.Context(), value("old_password"), value("password"))
				}
				if err == nil {
					if action == "reset" {
						_ = b.Logout(r.Context())
						http.Redirect(w, r, prefix+"/login", 303)
					} else {
						http.Redirect(w, r, prefix, 303)
					}
					return
				}
				p.Error = "Unable to update password. Check your credentials or request a new reset link."
				if action == "change-password" {
					p.Fields[0].Error = "Check your current password."
				} else {
					p.Fields[1].Error = "Check the new password or request a new link."
				}
				status = 422
			case "revoke-session":
				err = b.service.RevokeSession(r.Context(), user.ID, value("session_id"))
				if err == nil {
					if value("session_id") == digest(b.sessions.GetString(r.Context(), browserTokenKey)) {
						err = b.sessions.Logout(r.Context())
						http.Redirect(w, r, prefix+"/login", 303)
					} else {
						http.Redirect(w, r, prefix, 303)
					}
					if err == nil {
						return
					}
				}
				http.Error(w, "Unable to revoke session", 400)
				return
			case "logout", "revoke":
				if action == "revoke" {
					err = b.service.Revoke(r.Context(), user.ID)
				}
				if err == nil {
					err = b.Logout(r.Context())
				}
				if err == nil {
					http.Redirect(w, r, prefix+"/login", 303)
					return
				}
				http.Error(w, "Unable to sign out", 503)
				return
			}
			if passwordUnavailable(w, err) {
				return
			}
			if err != nil && !errors.Is(err, ErrCredentials) {
				observability.Logger(r.Context(), options.Logger).Error("account action failed", "action", action)
			}
			p.CSRF = b.CSRFToken(r.Context())
		}
		page := options.Page
		if page.Body == nil {
			page = accountui.Page
		}
		if err := (ui.Renderer{}).HTML(r.Context(), w, status, page.Call(p, accountui.Slots{})); err != nil {
			observability.Logger(r.Context(), options.Logger).Error("account page render failed")
			if !ui.Committed(err) {
				http.Error(w, "Internal Server Error", 500)
			}
		}
	}
}

// refuseWhileImpersonating lets an impersonation session read the subject's
// account pages but refuses every account action that could create a durable
// credential, change the account's identity or manage its sessions. It denies
// by default: only ending the impersonation is allowed, so an account route
// added later cannot forget the check. OIDC flows are refused entirely, since
// a callback can link an identity or replace the browser session.
func refuseWhileImpersonating(prefix string) cicadel.Middleware {
	allowed := map[string]bool{prefix + "/logout": true, prefix + "/impersonate/stop": true}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, impersonating := ImpersonatorFromContext(r.Context()); impersonating {
				safe := r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions
				if (!safe && !allowed[r.URL.Path]) || strings.HasPrefix(r.URL.Path, prefix+"/oidc/") {
					w.Header().Set("Cache-Control", "no-store")
					http.Error(w, "Not available while impersonating", http.StatusForbidden)
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

const accountFormBytes = 8 << 10

// limitAccountForms bounds account page bodies to 8 KiB, inside the
// application's own limit.
func limitAccountForms(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, accountFormBytes)
		next.ServeHTTP(w, r)
	})
}

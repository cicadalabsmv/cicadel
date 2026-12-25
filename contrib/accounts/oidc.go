package accounts

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/observability"
	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
	"golang.org/x/sync/singleflight"
)

// GoogleIssuer is Google's OpenID Connect issuer.
const GoogleIssuer = "https://accounts.google.com"

// OIDCProvider configures sign-in with an OpenID Connect provider using the
// authorization-code flow with PKCE (S256), a nonce and a session-bound
// state. Register it with Pages.Providers; Options.GoogleClientID and
// GoogleClientSecret add Google without code.
type OIDCProvider struct {
	// Name identifies the provider in URLs and stored identities: lower-case
	// letters, digits and hyphens, such as "google". Keep it stable: linked
	// identities are stored under it.
	Name string
	// Label is the sign-in button text, such as "Continue with Google".
	Label string
	// Issuer is the provider's issuer URL. Its discovery document is
	// fetched on first use and cached; a failed discovery is retried.
	Issuer       string
	ClientID     string
	ClientSecret string
	// Scopes default to openid, email and profile.
	Scopes []string
	// AuthParams are added to the authorization URL, for example
	// {"prompt": "select_account"} or {"hd": "example.com"}.
	AuthParams map[string]string
	// HTTPClient is used for discovery, token exchange and signing keys;
	// nil uses a client with a 10 second timeout and a cloned
	// http.DefaultTransport with TLS 1.3 minimum (offering Go 1.26's hybrid
	// ML-KEM key exchange first).
	HTTPClient *http.Client
	// SupportedSigningAlgs restricts the JWS algorithms accepted when verifying
	// ID tokens (for example []string{"RS256"} or []string{"ES256"}). When
	// empty, go-oidc uses the provider's advertised algorithms (defaulting to
	// RS256). Use this to pin algorithms or opt into post-quantum algorithms
	// such as ML-DSA once supported by go-jose/go-oidc and upstream identity
	// providers.
	SupportedSigningAlgs []string
}

// Google returns the Google provider for an OAuth client of type "Web
// application". Register PublicURL + "/accounts/oidc/google/callback" (with
// your Pages prefix) as its authorized redirect URI.
func Google(clientID, clientSecret string) OIDCProvider {
	return OIDCProvider{Name: "google", Label: "Continue with Google", Issuer: GoogleIssuer, ClientID: clientID, ClientSecret: clientSecret}
}

var providerName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

func (p OIDCProvider) validate() error {
	if !providerName.MatchString(p.Name) {
		return fmt.Errorf("accounts: OIDC provider name %q must be lower-case letters, digits and hyphens", p.Name)
	}
	if p.ClientID == "" || p.ClientSecret == "" {
		return fmt.Errorf("accounts: OIDC provider %q requires a client id and secret", p.Name)
	}
	if _, err := webOrigin(p.Issuer, true); err != nil {
		return fmt.Errorf("accounts: OIDC provider %q issuer: %w", p.Name, err)
	}
	return nil
}

// webOrigin checks an HTTPS URL, or an http://localhost URL for development
// and tests, and returns its origin. pathAllowed permits a path.
func webOrigin(raw string, pathAllowed bool) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("must be an absolute http(s) URL without credentials, query or fragment")
	}
	if !pathAllowed && u.Path != "" && u.Path != "/" {
		return "", errors.New("must be an origin without a path")
	}
	switch u.Scheme {
	case "https":
	case "http":
		host := u.Hostname()
		ip := net.ParseIP(host)
		if host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return "", errors.New("must use https (http is allowed only for localhost)")
		}
	default:
		return "", errors.New("must use https")
	}
	return u.Scheme + "://" + u.Host, nil
}

// oidcClient is a configured provider with lazily discovered endpoints.
type oidcClient struct {
	config   OIDCProvider
	redirect string
	client   *http.Client

	discovery singleflight.Group
	state     atomic.Pointer[oidcState]
}

// Published as one immutable snapshot only after validating both endpoints.
type oidcState struct {
	origin   string
	oauth    *oauth2.Config
	verifier *oidc.IDTokenVerifier
}

func defaultOIDCClient() *http.Client {
	var tr *http.Transport
	if base, ok := http.DefaultTransport.(*http.Transport); ok && base != nil {
		tr = base.Clone()
	} else {
		tr = &http.Transport{Proxy: http.ProxyFromEnvironment}
	}
	if tr.TLSClientConfig == nil {
		tr.TLSClientConfig = &tls.Config{}
	}
	if tr.TLSClientConfig.MinVersion < tls.VersionTLS13 {
		tr.TLSClientConfig.MinVersion = tls.VersionTLS13
	}
	return &http.Client{Timeout: 10 * time.Second, Transport: tr}
}

func newOIDCClient(p OIDCProvider, redirect string) *oidcClient {
	client := p.HTTPClient
	if client == nil {
		client = defaultOIDCClient()
	}
	if len(p.Scopes) == 0 {
		p.Scopes = []string{oidc.ScopeOpenID, "email", "profile"}
	}
	if len(p.SupportedSigningAlgs) > 0 {
		p.SupportedSigningAlgs = append([]string(nil), p.SupportedSigningAlgs...)
	}
	if p.Label == "" {
		p.Label = "Continue with " + p.Name
	}
	c := &oidcClient{config: p, redirect: redirect, client: client}
	origin, _ := webOrigin(p.Issuer, true) // already checked by OIDCProvider.validate
	c.state.Store(&oidcState{origin: origin})
	return c
}

// authOrigin never waits for discovery. Account forms stay same-origin;
// only the provider handoff uses the discovered authorization origin.
func (c *oidcClient) authOrigin() string {
	return c.state.Load().origin
}

func (c *oidcClient) discover(ctx context.Context) (*oauth2.Config, *oidc.IDTokenVerifier, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if state := c.state.Load(); state.oauth != nil {
		return state.oauth, state.verifier, nil
	}
	result := c.discovery.DoChan("provider", func() (any, error) {
		// A previous flight may have completed since the first cache read.
		if state := c.state.Load(); state.oauth != nil {
			return state, nil
		}
		// Each caller may stop waiting independently. The shared fetch has
		// its own deadline, even if the initiating request disconnects.
		fetch, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		return c.fetchProvider(oidc.ClientContext(fetch, c.client))
	})
	select {
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	case r := <-result:
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		if r.Err != nil {
			return nil, nil, r.Err
		}
		state := r.Val.(*oidcState)
		return state.oauth, state.verifier, nil
	}
}

func (c *oidcClient) fetchProvider(ctx context.Context) (*oidcState, error) {
	provider, err := oidc.NewProvider(ctx, c.config.Issuer)
	if err != nil {
		return nil, fmt.Errorf("accounts: OIDC discovery for %q: %w", c.config.Name, err)
	}
	endpoint := provider.Endpoint()
	origin, err := webOrigin(endpoint.AuthURL, true)
	if err != nil {
		return nil, fmt.Errorf("accounts: OIDC provider %q authorization endpoint %w", c.config.Name, err)
	}
	if _, err := webOrigin(endpoint.TokenURL, true); err != nil {
		return nil, fmt.Errorf("accounts: OIDC provider %q token endpoint %w", c.config.Name, err)
	}
	oauth := &oauth2.Config{ClientID: c.config.ClientID, ClientSecret: c.config.ClientSecret, RedirectURL: c.redirect, Endpoint: endpoint, Scopes: c.config.Scopes}
	verifier := provider.Verifier(&oidc.Config{
		ClientID:             c.config.ClientID,
		SupportedSigningAlgs: c.config.SupportedSigningAlgs,
	})
	state := &oidcState{origin: origin, oauth: oauth, verifier: verifier}
	c.state.Store(state)
	return state, nil
}

const (
	oidcFlowKey      = "accounts_oidc_flow"
	oidcHandoffKey   = "accounts_oidc_handoff"
	oidcFlowLifetime = 10 * time.Minute
)

// oidcHandoff is the single-use authorization URL handed off from the
// same-origin POST to the GET /oidc/{provider}/go page, so strict
// form-action 'self' CSP does not block cross-origin or multi-hop IdP
// redirects in Chromium and Safari.
type oidcHandoff struct {
	Provider string `json:"p"`
	Target   string `json:"u"`
	Origin   string `json:"o"`
	Started  int64  `json:"t"`
}

func validAuthTarget(raw, expectedOrigin string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" {
		return false
	}
	base := &url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path}
	origin, err := webOrigin(base.String(), true)
	// The POST may have run on a different replica. Older sessions
	// predate the origin field and still require full URL validation.
	return err == nil && (expectedOrigin == "" || origin == expectedOrigin)
}

// oidcFlow is the in-flight sign-in, kept in the server-side session.
type oidcFlow struct {
	Provider string `json:"p"`
	State    string `json:"s"`
	Nonce    string `json:"n"`
	Verifier string `json:"v"`
	Next     string `json:"x,omitempty"`
	// Link is the signed-in user connecting this identity; zero signs in.
	Link    int64 `json:"l,omitempty"`
	Started int64 `json:"t"`
}

func randomString() string {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b[:])
}

// begin stores a new flow in the session and returns the authorization URL.
func (b *Browser) beginOIDC(ctx context.Context, c *oidcClient, next string, link int64) (string, error) {
	config, _, err := c.discover(ctx)
	if err != nil {
		return "", err
	}
	flow := oidcFlow{Provider: c.config.Name, State: randomString(), Nonce: randomString(), Verifier: oauth2.GenerateVerifier(), Next: next, Link: link, Started: time.Now().Unix()}
	encoded, err := json.Marshal(flow)
	if err != nil {
		return "", err
	}
	b.sessions.Put(ctx, oidcFlowKey, string(encoded))
	options := []oauth2.AuthCodeOption{oauth2.S256ChallengeOption(flow.Verifier), oidc.Nonce(flow.Nonce)}
	for k, v := range c.config.AuthParams {
		options = append(options, oauth2.SetAuthURLParam(k, v))
	}
	return config.AuthCodeURL(flow.State, options...), nil
}

// errOIDCCallback covers a missing, expired or mismatched flow, a provider
// error and a token that fails verification.
var errOIDCCallback = errors.New("accounts: invalid sign-in callback")

// errOIDCCancelled reports that the provider returned an error, usually
// because the user declined.
var errOIDCCancelled = errors.New("accounts: sign-in cancelled at the provider")

// completeOIDC consumes the session's flow, validates the callback, redeems
// the code with the PKCE verifier and verifies the ID token and nonce.
func (b *Browser) completeOIDC(ctx context.Context, c *oidcClient, query url.Values) (Identity, oidcFlow, error) {
	var flow oidcFlow
	b.sessions.Remove(ctx, oidcHandoffKey)
	encoded := b.sessions.PopString(ctx, oidcFlowKey)
	if encoded == "" || json.Unmarshal([]byte(encoded), &flow) != nil {
		return Identity{}, oidcFlow{}, fmt.Errorf("%w: no sign-in in progress", errOIDCCallback)
	}
	if flow.Provider != c.config.Name || time.Since(time.Unix(flow.Started, 0)) > oidcFlowLifetime || flow.State == "" || flow.Nonce == "" || flow.Verifier == "" {
		return Identity{}, flow, fmt.Errorf("%w: expired or for another provider", errOIDCCallback)
	}
	if subtle.ConstantTimeCompare([]byte(flow.State), []byte(query.Get("state"))) != 1 {
		return Identity{}, flow, fmt.Errorf("%w: state mismatch", errOIDCCallback)
	}
	if query.Get("error") != "" {
		return Identity{}, flow, errOIDCCancelled
	}
	code := query.Get("code")
	if code == "" {
		return Identity{}, flow, fmt.Errorf("%w: missing code", errOIDCCallback)
	}
	config, verifier, err := c.discover(ctx)
	if err != nil {
		return Identity{}, flow, err
	}
	ctx, cancel := context.WithTimeout(oidc.ClientContext(ctx, c.client), 15*time.Second)
	defer cancel()
	token, err := config.Exchange(ctx, code, oauth2.VerifierOption(flow.Verifier))
	if err != nil {
		return Identity{}, flow, fmt.Errorf("%w: code exchange: %v", errOIDCCallback, err)
	}
	raw, _ := token.Extra("id_token").(string)
	if raw == "" {
		return Identity{}, flow, fmt.Errorf("%w: no id_token", errOIDCCallback)
	}
	idToken, err := verifier.Verify(ctx, raw)
	if err != nil {
		return Identity{}, flow, fmt.Errorf("%w: %v", errOIDCCallback, err)
	}
	if subtle.ConstantTimeCompare([]byte(idToken.Nonce), []byte(flow.Nonce)) != 1 {
		return Identity{}, flow, fmt.Errorf("%w: nonce mismatch", errOIDCCallback)
	}
	var claims struct {
		Email         string `json:"email"`
		EmailVerified any    `json:"email_verified"`
		Name          string `json:"name"`
		GivenName     string `json:"given_name"`
		FamilyName    string `json:"family_name"`
		Picture       string `json:"picture"`
	}
	id := Identity{Provider: c.config.Name, Subject: idToken.Subject}
	if err := idToken.Claims(&claims); err != nil {
		return Identity{}, flow, fmt.Errorf("%w: claims: %v", errOIDCCallback, err)
	}
	if err := idToken.Claims(&id.Claims); err != nil {
		return Identity{}, flow, fmt.Errorf("%w: claims: %v", errOIDCCallback, err)
	}
	id.Email, id.Name, id.GivenName, id.FamilyName, id.Picture = claims.Email, claims.Name, claims.GivenName, claims.FamilyName, claims.Picture
	// Some providers send email_verified as the string "true".
	switch v := claims.EmailVerified.(type) {
	case bool:
		id.EmailVerified = v
	case string:
		id.EmailVerified = strings.EqualFold(v, "true")
	}
	if id.Subject == "" {
		return Identity{}, flow, fmt.Errorf("%w: missing subject", errOIDCCallback)
	}
	return id, flow, nil
}

// LoginIdentity signs the browser in with a verified identity, like Login:
// the cookie session and CSRF token rotate and the account token stays in
// the server-side session.
func (b *Browser) LoginIdentity(ctx context.Context, id Identity) error {
	raw, userID, err := b.service.loginIdentityAndEmit(ctx, id)
	if err != nil {
		return err
	}
	return b.establishUser(ctx, raw, userID)
}

// establish binds a new account session token to the browser session.
func (b *Browser) establish(ctx context.Context, raw string) error {
	u, err := b.service.Current(ctx, raw)
	if err != nil {
		_ = b.service.discard(ctx, raw)
		return err
	}
	return b.establishUser(ctx, raw, u.ID)
}

func (b *Browser) establishUser(ctx context.Context, raw string, userID int64) error {
	if actor := b.sessions.GetString(ctx, browserActorKey); actor != "" {
		// Signing in during an impersonation ends it and the superuser's session.
		if err := b.service.Logout(ctx, actor); err != nil {
			_ = b.service.discard(ctx, raw)
			return err
		}
	}
	old := b.sessions.GetString(ctx, browserTokenKey)
	if old != "" {
		// Signing in again ends the previous account session: LoggedOut.
		if err := b.service.Logout(ctx, old); err != nil {
			_ = b.service.discard(ctx, raw)
			return err
		}
	}
	if err := b.sessions.Login(ctx, userID); err != nil {
		_ = b.service.discard(ctx, raw)
		return err
	}
	b.sessions.Put(ctx, browserTokenKey, raw)
	return nil
}

func (b *Browser) provider(name string) *oidcClient {
	for _, c := range b.providers {
		if c.config.Name == name {
			return c
		}
	}
	return nil
}

type pageErrorKey struct{}
type pageError struct {
	message string
	status  int
}

// loginFailure renders the sign-in page with a fixed message.
func (b *Browser) loginFailure(options Pages, prefix string, w http.ResponseWriter, r *http.Request, status int, message string) {
	r = r.Clone(context.WithValue(r.Context(), pageErrorKey{}, pageError{message, status}))
	r.Method = http.MethodGet
	r.URL.RawQuery = ""
	b.page(options, prefix, "login")(w, r)
}

func (b *Browser) oidcStart(options Pages, prefix string, clients map[string]*oidcClient) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		c := clients[r.PathValue("provider")]
		if c == nil {
			http.NotFound(w, r)
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid form", http.StatusBadRequest)
			return
		}
		next := r.PostForm.Get("next")
		if !localPath(next) {
			next = ""
		}
		var link int64
		if r.PostForm.Get("intent") == "link" {
			user, ok := UserFromContext(r.Context())
			if !ok {
				http.Redirect(w, r, prefix+"/login", http.StatusSeeOther)
				return
			}
			link = user.ID
		}
		target, err := b.beginOIDC(r.Context(), c, next, link)
		if err != nil {
			observability.Logger(r.Context(), options.Logger).Error("account sign-in provider unavailable", "provider", c.config.Name, "error", err)
			b.loginFailure(options, prefix, w, r, http.StatusServiceUnavailable, c.config.Label+" is unavailable. Try again later.")
			return
		}
		handoff, err := json.Marshal(oidcHandoff{Provider: c.config.Name, Target: target, Origin: c.authOrigin(), Started: time.Now().Unix()})
		if err != nil {
			observability.Logger(r.Context(), options.Logger).Error("account sign-in handoff encoding failed", "provider", c.config.Name, "error", err)
			b.loginFailure(options, prefix, w, r, http.StatusServiceUnavailable, c.config.Label+" is unavailable. Try again later.")
			return
		}
		b.sessions.Put(r.Context(), oidcHandoffKey, string(handoff))
		http.Redirect(w, r, prefix+"/oidc/"+c.config.Name+"/go", http.StatusSeeOther)
	}
}

func (b *Browser) oidcHandoff(options Pages, prefix string, clients map[string]*oidcClient) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		c := clients[r.PathValue("provider")]
		if c == nil {
			http.NotFound(w, r)
			return
		}
		var handoff oidcHandoff
		encoded := b.sessions.PopString(r.Context(), oidcHandoffKey)
		if encoded == "" || json.Unmarshal([]byte(encoded), &handoff) != nil ||
			handoff.Provider != c.config.Name ||
			time.Since(time.Unix(handoff.Started, 0)) > oidcFlowLifetime ||
			!validAuthTarget(handoff.Target, handoff.Origin) {
			b.loginFailure(options, prefix, w, r, http.StatusBadRequest, "Unable to sign in. Start again from this page.")
			return
		}
		escapedTarget := html.EscapeString(handoff.Target)
		escapedLabel := html.EscapeString(strings.TrimPrefix(c.config.Label, "Continue with "))
		w.Header().Set("Content-Security-Policy", "default-src 'none'; form-action 'none'; base-uri 'none'; frame-ancestors 'none'")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, "<!doctype html><html><head><meta charset=\"utf-8\"><meta http-equiv=\"refresh\" content=\"0;url=%s\"><title>Signing in</title></head><body><p><a href=\"%s\">Continue to %s</a></p></body></html>", escapedTarget, escapedTarget, escapedLabel)
	}
}

func (b *Browser) oidcCallback(options Pages, prefix string, clients map[string]*oidcClient) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		// Keep no-referrer on the callback response itself so successful 303
		// redirects and plain errors do not leak ?code=&state= in Referer.
		// When loginFailure renders the HTML login form via b.page, b.page
		// overrides Referrer-Policy to same-origin so form POSTs work in browsers.
		w.Header().Set("Referrer-Policy", "no-referrer")
		c := clients[r.PathValue("provider")]
		if c == nil {
			http.NotFound(w, r)
			return
		}
		logger := observability.Logger(r.Context(), options.Logger)
		id, flow, err := b.completeOIDC(r.Context(), c, r.URL.Query())
		if err != nil {
			if errors.Is(err, errOIDCCancelled) {
				b.loginFailure(options, prefix, w, r, http.StatusForbidden, "Sign-in was cancelled.")
				return
			}
			logger.Warn("account sign-in callback rejected", "provider", c.config.Name, "error", err)
			b.loginFailure(options, prefix, w, r, http.StatusBadRequest, "Unable to sign in. Start again from this page.")
			return
		}
		if flow.Link != 0 {
			user, ok := UserFromContext(r.Context())
			if !ok || user.ID != flow.Link {
				b.loginFailure(options, prefix, w, r, http.StatusForbidden, "Sign in again to connect this account.")
				return
			}
			if err := b.service.LinkIdentity(r.Context(), user.ID, id); err != nil {
				if !errors.Is(err, ErrIdentityConflict) && !errors.Is(err, ErrCredentials) {
					logger.Error("account identity link failed", "provider", c.config.Name)
				}
				http.Error(w, "This "+strings.TrimPrefix(c.config.Label, "Continue with ")+" account cannot be connected.", http.StatusConflict)
				return
			}
			http.Redirect(w, r, prefix, http.StatusSeeOther)
			return
		}
		if err := b.LoginIdentity(r.Context(), id); err != nil {
			switch {
			case errors.Is(err, ErrIdentityNotLinked):
				b.loginFailure(options, prefix, w, r, http.StatusForbidden, "No account is connected to this "+strings.TrimPrefix(c.config.Label, "Continue with ")+" account. Sign in with your password, then connect it from your account page.")
			case errors.Is(err, ErrIdentityConflict):
				b.loginFailure(options, prefix, w, r, http.StatusConflict, "An account already uses this email address. Sign in with your password, then connect it from your account page.")
			case errors.Is(err, ErrCredentials):
				b.loginFailure(options, prefix, w, r, http.StatusForbidden, "Unable to sign in.")
			default:
				logger.Error("account identity sign-in failed", "provider", c.config.Name)
				b.loginFailure(options, prefix, w, r, http.StatusServiceUnavailable, "Unable to sign in. Try again later.")
			}
			return
		}
		target := prefix
		if localPath(flow.Next) {
			target = flow.Next
		}
		http.Redirect(w, r, target, http.StatusSeeOther)
	}
}

func (b *Browser) oidcUnlink(options Pages, prefix string, clients map[string]*oidcClient) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		name := r.PathValue("provider")
		if clients[name] == nil {
			http.NotFound(w, r)
			return
		}
		user, ok := UserFromContext(r.Context())
		if !ok {
			http.Redirect(w, r, prefix+"/login", http.StatusSeeOther)
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid form", http.StatusBadRequest)
			return
		}
		err := b.service.UnlinkIdentity(r.Context(), user.ID, name, r.PostForm.Get("subject"))
		if errors.Is(err, ErrLastCredential) {
			http.Error(w, "Set a password before disconnecting your only sign-in method.", http.StatusConflict)
			return
		}
		if err != nil {
			observability.Logger(r.Context(), options.Logger).Error("account identity unlink failed", "provider", name)
			http.Error(w, "Unable to disconnect", http.StatusServiceUnavailable)
			return
		}
		http.Redirect(w, r, prefix, http.StatusSeeOther)
	}
}

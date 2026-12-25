package cicadel

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"github.com/cicadalabsmv/cicadel/pkg/signing"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

// testApp builds a debug Application for the whitebox tests in this file.
// Blackbox tests of this package live in internal/cicadeltest.
func testApp(t *testing.T, apps ...App) *Application {
	t.Helper()
	s := settings.Defaults()
	s.Debug = true
	a, e := New(s, apps)
	if e != nil {
		t.Fatal(e)
	}
	return a
}

func secureSettings() settings.Settings {
	s := settings.Defaults()
	s.AllowedHosts = []string{"example.com"}
	s.HSTSSeconds = settings.HSTSYear
	s.ContentSecurityPolicy = settings.DefaultContentSecurityPolicy
	s.TrustedProxies = []string{"10.0.0.0/8"}
	return s
}

type seen struct {
	https  bool
	remote string
}

func serve(s settings.Settings, r *http.Request, own func(http.ResponseWriter)) (*httptest.ResponseRecorder, seen) {
	var got seen
	h := limits(s, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = seen{security.IsHTTPS(r), r.RemoteAddr}
		if own != nil {
			own(w)
		}
	}))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w, got
}

func request(remote string, headers map[string]string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "http://example.com/a?b=1", nil)
	r.RemoteAddr = remote
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	return r
}

func TestSecurityHeaders(t *testing.T) {
	s := secureSettings()
	w, got := serve(s, request("203.0.113.9:4000", nil), nil)
	h := w.Header()
	if got.https || h.Get("Strict-Transport-Security") != "" {
		t.Fatalf("plain HTTP must not get HSTS: %v %q", got, h.Get("Strict-Transport-Security"))
	}
	if h.Get("Content-Security-Policy") != settings.DefaultContentSecurityPolicy || h.Get("X-Frame-Options") != "DENY" {
		t.Fatalf("headers: %v", h)
	}

	r := request("203.0.113.9:4000", nil)
	r.TLS = &tls.ConnectionState{}
	w, _ = serve(s, r, func(w http.ResponseWriter) { w.Header().Set("Content-Security-Policy", "default-src 'none'") })
	if w.Header().Get("Strict-Transport-Security") != "max-age=31536000" {
		t.Fatalf("HSTS: %q", w.Header().Get("Strict-Transport-Security"))
	}
	if w.Header().Get("Content-Security-Policy") != "default-src 'none'" {
		t.Fatal("handler policy must replace the default")
	}

	s.Debug = true
	w, _ = serve(s, r, nil)
	if w.Header().Get("Strict-Transport-Security") != "" {
		t.Fatal("debug must not pin HTTPS")
	}

	s = settings.Defaults()
	s.AllowedHosts = []string{"example.com"}
	w, _ = serve(s, r, nil)
	if w.Header().Get("Content-Security-Policy") != "" || w.Header().Get("Strict-Transport-Security") != "" {
		t.Fatal("zero settings must send neither header")
	}
}

func TestTrustedProxies(t *testing.T) {
	s := secureSettings()
	fwd := map[string]string{"X-Forwarded-Proto": "https", "X-Forwarded-For": "198.51.100.1, 192.0.2.7, 10.1.1.1"}
	cases := []struct {
		name, remote, client string
		https                bool
		headers              map[string]string
		protoLines           []string
	}{
		{"untrusted peer is ignored", "203.0.113.9:4000", "203.0.113.9:4000", false, fwd, nil},
		{"rightmost untrusted hop wins", "10.0.0.2:4000", "192.0.2.7:0", true, fwd, nil},
		{"http proto", "10.0.0.2:4000", "192.0.2.7:0", false, map[string]string{"X-Forwarded-Proto": "http", "X-Forwarded-For": "192.0.2.7"}, nil},
		{"single proxy rejects spoofed client proto", "10.0.0.2:4000", "192.0.2.7:0", false, map[string]string{"X-Forwarded-Proto": "https, http", "X-Forwarded-For": "198.51.100.1, 192.0.2.7"}, nil},
		{"two-tier trusted proxies https then http", "10.0.0.2:4000", "192.0.2.7:0", true, map[string]string{"X-Forwarded-Proto": "https, http", "X-Forwarded-For": "192.0.2.7, 10.1.1.1"}, nil},
		{"two-tier trusted proxies separate proto headers", "10.0.0.2:4000", "192.0.2.7:0", true, map[string]string{"X-Forwarded-For": "192.0.2.7, 10.1.1.1"}, []string{"https", "http"}},
		{"two-tier trusted proxies http then https", "10.0.0.2:4000", "192.0.2.7:0", false, map[string]string{"X-Forwarded-Proto": "http, https", "X-Forwarded-For": "192.0.2.7, 10.1.1.1"}, nil},
		{"two-tier trusted proxies reject spoofed client proto", "10.0.0.2:4000", "192.0.2.7:0", false, map[string]string{"X-Forwarded-Proto": "https, http, http", "X-Forwarded-For": "198.51.100.1, 192.0.2.7, 10.1.1.1"}, nil},
		{"two-tier trusted proxies fail closed on empty outer proto", "10.0.0.2:4000", "192.0.2.7:0", false, map[string]string{"X-Forwarded-Proto": ", https", "X-Forwarded-For": "192.0.2.7, 10.1.1.1"}, nil},
		{"malformed hop keeps proxy", "10.0.0.2:4000", "10.0.0.2:4000", false, map[string]string{"X-Forwarded-For": "nonsense"}, nil},
		{"no headers", "10.0.0.2:4000", "10.0.0.2:4000", false, nil, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := request(c.remote, c.headers)
			for _, line := range c.protoLines {
				r.Header.Add("X-Forwarded-Proto", line)
			}
			_, got := serve(s, r, nil)
			if got.https != c.https || got.remote != c.client {
				t.Fatalf("got %+v want https=%v remote=%s", got, c.https, c.client)
			}
		})
	}
	_, got := serve(s, request("10.0.0.2:4000", fwd), nil)
	if !got.https {
		t.Fatal("trusted proxy https")
	}
}

func TestSecureRedirect(t *testing.T) {
	s := secureSettings()
	s.SecureRedirect = true
	w, _ := serve(s, request("203.0.113.9:4000", map[string]string{"X-Forwarded-Proto": "https"}), nil)
	if w.Code != http.StatusPermanentRedirect || w.Header().Get("Location") != "https://example.com/a?b=1" {
		t.Fatalf("spoofed proto must still redirect: %d %q", w.Code, w.Header().Get("Location"))
	}
	w, _ = serve(s, request("10.0.0.2:4000", map[string]string{"X-Forwarded-Proto": "https"}), nil)
	if w.Code != http.StatusOK || w.Header().Get("Strict-Transport-Security") == "" {
		t.Fatalf("proxied https: %d %v", w.Code, w.Header())
	}
	bad := request("203.0.113.9:4000", nil)
	bad.Host = "evil.test"
	if w, _ = serve(s, bad, nil); w.Code != http.StatusBadRequest {
		t.Fatalf("disallowed host must fail before redirecting: %d", w.Code)
	}
	s.Debug = true
	if w, _ = serve(s, request("203.0.113.9:4000", nil), nil); w.Code != http.StatusOK {
		t.Fatal("debug must not redirect")
	}
}

func TestDeploymentSecurityChecks(t *testing.T) {
	ids := func(s settings.Settings) map[string]bool {
		app := &Application{Settings: s}
		msgs, err := app.SystemChecks(t.Context(), true)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]bool{}
		for _, m := range msgs {
			out[m.ID] = true
		}
		return out
	}
	s := settings.Defaults()
	s.AllowedHosts = []string{"example.com"}
	got := ids(s)
	for _, id := range []string{"settings:hsts", "settings:secure_redirect", "settings:trusted_proxies", "settings:csp", "settings:secret_key"} {
		if !got[id] {
			t.Errorf("missing %s", id)
		}
	}
	app := &Application{Settings: s}
	msgs, err := app.SystemChecks(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	var foundProxyWarn bool
	for _, m := range msgs {
		if m.ID == "settings:trusted_proxies" {
			foundProxyWarn = true
			if m.Severity != Warning {
				t.Fatalf("settings:trusted_proxies severity = %s, want warning", m.Severity)
			}
		}
	}
	if !foundProxyWarn {
		t.Fatal("missing settings:trusted_proxies warning")
	}
	s = secureSettings()
	s.SecureRedirect = true
	s.StaticURL = "https://cdn.example.net/assets/"
	if got = ids(s); !got["settings:csp_static"] || got["settings:hsts"] || got["settings:csp"] {
		t.Fatalf("checks: %v", got)
	}
	s.ContentSecurityPolicy += "; style-src 'self' https://cdn.example.net"
	s.SecretKey = signing.GenerateKey()
	if got = ids(s); len(got) != 0 {
		t.Fatalf("expected clean deploy checks: %v", got)
	}
}

func TestFrameSourcesAndStyleAttributesPolicy(t *testing.T) {
	s := secureSettings()
	s.FrameSources = []string{"https://www.youtube-nocookie.com", "https://player.vimeo.com/"}
	s.StyleAttributes = true
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	want := settings.DefaultContentSecurityPolicy + "; frame-src https://www.youtube-nocookie.com https://player.vimeo.com; style-src-attr 'unsafe-inline'"
	if got := s.Policy(); got != want {
		t.Fatal(got)
	}
	w, _ := serve(s, request("192.0.2.1:1", nil), nil)
	if got := w.Header().Get("Content-Security-Policy"); got != want {
		t.Fatal(got)
	}
	plain := secureSettings()
	plain.ContentSecurityPolicy += ";"
	if plain.Policy() != plain.ContentSecurityPolicy {
		t.Fatal("policy changed without additions")
	}
	none := secureSettings()
	none.ContentSecurityPolicy, none.FrameSources = "", []string{"https://x.test"}
	if none.Policy() != "" {
		t.Fatal("policy sent without a base policy")
	}
	for name, mutate := range map[string]func(*settings.Settings){
		"duplicate frame-src": func(s *settings.Settings) {
			s.ContentSecurityPolicy += "; frame-src 'none'"
			s.FrameSources = []string{"https://x.test"}
		},
		"duplicate style attr": func(s *settings.Settings) {
			s.ContentSecurityPolicy += "; Style-Src-Attr 'none'"
			s.StyleAttributes = true
		},
		"path":               func(s *settings.Settings) { s.FrameSources = []string{"https://x.test/embed"} },
		"wildcard":           func(s *settings.Settings) { s.FrameSources = []string{"https://*.x.test"} },
		"injection":          func(s *settings.Settings) { s.FrameSources = []string{"https://x.test; script-src *"} },
		"http in production": func(s *settings.Settings) { s.FrameSources = []string{"http://x.test"} },
		"uppercase":          func(s *settings.Settings) { s.FrameSources = []string{"https://X.test"} },
		"keyword":            func(s *settings.Settings) { s.FrameSources = []string{"'self'"} },
		"credentials":        func(s *settings.Settings) { s.FrameSources = []string{"https://u@x.test"} },
		"query":              func(s *settings.Settings) { s.FrameSources = []string{"https://x.test?a"} },
	} {
		bad := secureSettings()
		mutate(&bad)
		if bad.Validate() == nil {
			t.Errorf("%s accepted", name)
		}
	}
	debug := secureSettings()
	debug.Debug, debug.FrameSources = true, []string{"http://localhost:8080"}
	if err := debug.Validate(); err != nil {
		t.Fatal(err)
	}
	env, err := settings.LoadWith(secureSettings(), func(k string) (string, bool) {
		return map[string]string{"CICADEL_FRAME_SOURCES": " https://a.test , ,https://b.test", "CICADEL_STYLE_ATTRIBUTES": "true"}[k], k == "CICADEL_FRAME_SOURCES" || k == "CICADEL_STYLE_ATTRIBUTES"
	})
	if err != nil || strings.Join(env.FrameSources, " ") != "https://a.test https://b.test" || !env.StyleAttributes {
		t.Fatal(env.FrameSources, env.StyleAttributes, err)
	}
	if _, err = settings.LoadWith(secureSettings(), func(k string) (string, bool) { return "maybe", k == "CICADEL_STYLE_ATTRIBUTES" }); err == nil {
		t.Fatal("invalid boolean accepted")
	}
}

// TestComponentEscapeHatchesThroughApplication renders an embed and reverses a
// URL inside handlers served by a real Application, so the frame sources and
// router come from the application context, and checks Application.Context
// gives background work the same services.
func TestComponentEscapeHatchesThroughApplication(t *testing.T) {
	s := secureSettings()
	s.FrameSources = []string{"https://www.youtube-nocookie.com"}
	page := func(w http.ResponseWriter, r *http.Request) {
		href, err := urls.Reverse(r.Context(), "guides:detail", "slug", "intro")
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		body := ui.Group(ui.Text(href+" "+urls.Current(r.Context())+" "+urls.Namespace(r.Context())), ui.Embed(ui.EmbedProps{Src: r.URL.Query().Get("src"), Title: "Video"}))
		if err := (ui.Renderer{}).HTML(r.Context(), w, 200, body); err != nil {
			http.Error(w, "render failed", 500)
		}
	}
	app, err := New(s, []App{{Name: "guides", Routes: urls.Include("/guides", "guides", urls.Path("GET", "/{slug}/", "detail", page))}})
	if err != nil {
		t.Fatal(err)
	}
	get := func(src string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "https://example.com/guides/x/?src="+src, nil)
		app.ServeHTTP(w, r)
		return w
	}
	w := get("https://www.youtube-nocookie.com/embed/abc")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "/guides/intro/ guides:detail guides") || !strings.Contains(w.Body.String(), `<iframe src="https://www.youtube-nocookie.com/embed/abc"`) {
		t.Fatal(w.Code, w.Body.String())
	}
	if !strings.Contains(w.Header().Get("Content-Security-Policy"), "frame-src https://www.youtube-nocookie.com") {
		t.Fatal(w.Header())
	}
	if w = get("https://evil.test/embed/abc"); w.Code != 500 || strings.Contains(w.Body.String(), "iframe") {
		t.Fatal("unlisted origin rendered", w.Code, w.Body.String())
	}
	ctx := app.Context(t.Context())
	if href, err := urls.Reverse(ctx, "guides:detail", "slug", "a"); err != nil || href != "/guides/a/" {
		t.Fatal(href, err)
	}
	if urls.Current(ctx) != "" {
		t.Fatal("background context has a current route")
	}
	var out bytes.Buffer
	if err := ui.Embed(ui.EmbedProps{Src: "https://www.youtube-nocookie.com/embed/a", Title: "x"}).Render(ctx, &out); err != nil {
		t.Fatal(err)
	}
}

type greeterConfig struct {
	Greeting string        `setting:"GREETING"`
	Timeout  time.Duration `setting:"TIMEOUT"`
	Token    string        `setting:"TOKEN,secret"`
}

func (c greeterConfig) Validate() error {
	if c.Timeout <= 0 {
		return errors.New("Timeout must be positive")
	}
	return nil
}

// greeterApp is a package constructor in the startpackage style: the project
// passes typed defaults and the app reads resolved values without globals.
func greeterApp(name string, defaults greeterConfig, seen *greeterConfig) App {
	config := settings.NewPackage(defaults)
	return App{Name: name, Settings: config, Start: func(context.Context) (Cleanup, error) {
		*seen = config.Value()
		return nil, nil
	}}
}

func loadedSettings(t *testing.T, values map[string]string) settings.Settings {
	t.Helper()
	s := settings.Defaults()
	s.Debug = true
	s, err := settings.LoadWith(s, func(key string) (string, bool) { v, ok := values[key]; return v, ok })
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestPackageSettingsResolveBeforeStart(t *testing.T) {
	var seen greeterConfig
	s := loadedSettings(t, map[string]string{"CICADEL_GREETER_GREETING": "Hi", "CICADEL_GREETER_TOKEN": "tok-secret"})
	a, err := New(s, []App{greeterApp("greeter", greeterConfig{Greeting: "Hello", Timeout: time.Second}, &seen)})
	if err != nil {
		t.Fatal(err)
	}
	if a.ready.Load() {
		t.Fatal("apps with package settings must be started before serving")
	}
	if err := a.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if seen.Greeting != "Hi" || seen.Timeout != time.Second || seen.Token != "tok-secret" {
		t.Fatalf("Start saw %+v", seen)
	}
	described := a.PackageSettings()
	if len(described) != 1 || described[0].App != "greeter" || len(described[0].Fields) != 3 {
		t.Fatalf("described %+v", described)
	}
	encoded, _ := json.Marshal(described)
	if strings.Contains(string(encoded), "tok-secret") || !strings.Contains(string(encoded), `"value":"[redacted]"`) || !strings.Contains(string(encoded), `"source":"environment"`) {
		t.Fatalf("description %s", encoded)
	}
}

func TestPackageSettingsAreEnvironmentIndependentByDefault(t *testing.T) {
	t.Setenv("CICADEL_GREETER_GREETING", "from process environment")
	var seen greeterConfig
	a := testApp(t, greeterApp("greeter", greeterConfig{Greeting: "Hello", Timeout: time.Second}, &seen))
	if err := a.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if seen.Greeting != "Hello" {
		t.Fatalf("unloaded settings read the process environment: %q", seen.Greeting)
	}
}

func TestInvalidPackageSettingsFailCheckWithoutValues(t *testing.T) {
	var seen greeterConfig
	s := loadedSettings(t, map[string]string{"CICADEL_GREETER_TIMEOUT": "forever-SECRET", "CICADEL_GREETER_TOKEN": "tok-secret"})
	started := false
	app := greeterApp("greeter", greeterConfig{Greeting: "Hello", Timeout: time.Second}, &seen)
	inner := app.Start
	app.Start = func(ctx context.Context) (Cleanup, error) { started = true; return inner(ctx) }
	a, err := New(s, []App{app})
	if err != nil {
		t.Fatalf("invalid values must be reported by check, not construction: %v", err)
	}
	messages, err := a.SystemChecks(t.Context(), false)
	if err != nil || len(messages) != 1 || messages[0].ID != "greeter:settings:invalid" || messages[0].Severity != Error {
		t.Fatalf("messages %+v %v", messages, err)
	}
	encoded, _ := json.Marshal(messages)
	if !strings.Contains(string(encoded), "CICADEL_GREETER_TIMEOUT must be a duration") || strings.Contains(string(encoded), "SECRET") || strings.Contains(string(encoded), "tok-secret") {
		t.Fatalf("diagnostic %s", encoded)
	}
	if err := a.Start(t.Context()); err == nil || started || !strings.Contains(err.Error(), "CICADEL_GREETER_TIMEOUT") {
		t.Fatalf("Start with invalid settings: %v started=%v", err, started)
	}

	// Validation runs on resolved values too.
	b, err := New(loadedSettings(t, map[string]string{"CICADEL_GREETER_TIMEOUT": "0s"}), []App{greeterApp("greeter", greeterConfig{Timeout: time.Second}, &seen)})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Check(t.Context()); err == nil || !strings.Contains(err.Error(), "app greeter settings: Timeout must be positive") {
		t.Fatalf("validation: %v", err)
	}
}

func TestPackageSettingsCollisions(t *testing.T) {
	type keyConfig struct {
		Key string `setting:"KEY"`
	}
	type barBaz struct {
		Value string `setting:"BAR_BAZ"`
	}
	type baz struct {
		Value string `setting:"BAZ"`
	}
	cases := map[string][]App{
		"core key": {{Name: "secret", Settings: settings.NewPackage(keyConfig{})}},
		"between apps": {
			{Name: "foo", Settings: settings.NewPackage(barBaz{})},
			{Name: "foo_bar", Settings: settings.NewPackage(baz{})},
		},
		"reserved check":  {{Name: "foo", Settings: settings.NewPackage(baz{}), SystemChecks: map[string]SystemCheck{"settings": {Run: func(context.Context) []CheckMessage { return nil }}}}},
		"bad declaration": {{Name: "foo", Settings: settings.NewPackage("not a struct")}},
	}
	for name, apps := range cases {
		s := settings.Defaults()
		s.Debug = true
		if _, err := New(s, apps); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	shared := settings.NewPackage(baz{})
	s := settings.Defaults()
	s.Debug = true
	if _, err := New(s, []App{{Name: "one", Settings: shared}, {Name: "two", Settings: shared}}); err == nil || !strings.Contains(err.Error(), "already resolved") {
		t.Fatalf("shared settings instance: %v", err)
	}
}

func TestPackageSettingsResolvedEarlyKeepValue(t *testing.T) {
	type lifetimes struct {
		Session time.Duration `setting:"SESSION"`
	}
	config := settings.NewPackage(lifetimes{Session: time.Hour})
	early, err := config.Resolve("accounts", func(key string) (string, bool) { return "2h", key == "CICADEL_ACCOUNTS_SESSION" })
	if err != nil || early.Session != 2*time.Hour {
		t.Fatal(early, err)
	}
	a := testApp(t, App{Name: "accounts", Settings: config})
	if config.Value().Session != 2*time.Hour {
		t.Fatal("application re-resolved settings the package already resolved")
	}
	if err := a.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
}

type routerConfig struct {
	Model  string `setting:"MODEL,env=OPENROUTER_MODEL"`
	APIKey string `setting:"API_KEY,secret,env=OPENROUTER_API_KEY"`
}

// Two apps may read the same conventional variable; each app's own
// CICADEL_<APP>_<NAME> key still takes precedence for that app.
func TestPackageSettingsConventionalEnvironment(t *testing.T) {
	s := loadedSettings(t, map[string]string{"OPENROUTER_API_KEY": "sk-shared", "OPENROUTER_MODEL": "small", "CICADEL_WRITER_MODEL": "large"})
	reader, writer := settings.NewPackage(routerConfig{Model: "default"}), settings.NewPackage(routerConfig{Model: "default"})
	a, err := New(s, []App{{Name: "reader", Settings: reader}, {Name: "writer", Settings: writer}})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if r, w := reader.Value(), writer.Value(); r.APIKey != "sk-shared" || w.APIKey != "sk-shared" || r.Model != "small" || w.Model != "large" {
		t.Fatalf("reader %+v writer %+v", r, w)
	}
	encoded, _ := json.Marshal(a.PackageSettings())
	got := string(encoded)
	for _, want := range []string{
		`{"name":"APIKey","key":"CICADEL_READER_API_KEY","env":"OPENROUTER_API_KEY","type":"string","secret":true,"value":"[redacted]","source":"conventional"}`,
		`{"name":"Model","key":"CICADEL_WRITER_MODEL","env":"OPENROUTER_MODEL","type":"string","secret":false,"value":"large","source":"environment"}`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("description %s lacks %s", got, want)
		}
	}
	if strings.Contains(got, "sk-shared") {
		t.Fatalf("secret leaked: %s", got)
	}
}

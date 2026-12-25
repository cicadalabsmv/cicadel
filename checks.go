package cicadel

import (
	"context"
	"fmt"
	"github.com/cicadalabsmv/cicadel/pkg/jobs"
	"github.com/cicadalabsmv/cicadel/pkg/static"
	"net/url"
	"slices"
	"strings"
)

func staticOrigin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	return u.Scheme + "://" + u.Host
}

func postgresSSLMode(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || (!strings.EqualFold(u.Scheme, "postgres") && !strings.EqualFold(u.Scheme, "postgresql")) {
		return "", false
	}
	vals := u.Query()["sslmode"]
	if len(vals) == 0 {
		return "", true
	}
	if slices.Contains(vals, "disable") {
		return "disable", true
	}
	if len(vals) == 1 {
		return vals[0], true
	}
	return "", true
}

// Severity is ordered by impact. Unknown severities are rejected as errors.
type Severity string

const (
	Info    Severity = "info"
	Warning Severity = "warning"
	Error   Severity = "error"
)

func (s Severity) Valid() bool { return s == Info || s == Warning || s == Error }
func (s Severity) AtLeast(threshold Severity) bool {
	rank := map[Severity]int{Info: 0, Warning: 1, Error: 2}
	return s.Valid() && threshold.Valid() && rank[s] >= rank[threshold]
}

// CheckMessage is a diagnostic, never a dump of configuration values. Package
// authors must keep secrets out of Message and Hint. IDs are local identifiers;
// SystemChecks qualifies them with the owning app and check name.
type CheckMessage struct {
	ID       string   `json:"id"`
	Severity Severity `json:"severity"`
	Message  string   `json:"message"`
	Hint     string   `json:"hint,omitempty"`
	cause    error
}

// SystemCheck must be read-only and honor ctx. Deployment checks run only when
// explicitly requested, never as part of ordinary application startup.
type SystemCheck struct {
	Deployment bool
	Run        func(context.Context) []CheckMessage
}

// SystemChecks returns deterministic diagnostics without starting services.
// Legacy checks remain supported and become error diagnostics.
func (a *Application) SystemChecks(ctx context.Context, deployment bool) ([]CheckMessage, error) {
	results := []CheckMessage{}
	if err := ctx.Err(); err != nil {
		return results, err
	}
	if err := a.Settings.Validate(); err != nil {
		results = append(results, CheckMessage{ID: "settings:invalid", Severity: Error, Message: err.Error(), cause: err})
	}
	if deployment {
		if a.Settings.Debug {
			results = append(results, CheckMessage{ID: "settings:debug", Severity: Error, Message: "Disable debug for deployment."})
		}
		if !a.Settings.SecureCookies {
			results = append(results, CheckMessage{ID: "settings:cookies", Severity: Error, Message: "Enable secure cookies for deployment."})
		}
		if len(a.Settings.AllowedHosts) == 0 {
			results = append(results, CheckMessage{ID: "settings:hosts", Severity: Error, Message: "Configure explicit allowed hosts for deployment."})
		}
		if a.Settings.SecretKey == "" {
			results = append(results, CheckMessage{ID: "settings:secret_key", Severity: Warning, Message: "Set CICADEL_SECRET_KEY so the application can sign tokens.", Hint: "Generate one with `cicadel secretkey`; keep it out of source control."})
		}
		if a.Settings.HSTSSeconds == 0 {
			results = append(results, CheckMessage{ID: "settings:hsts", Severity: Warning, Message: "Set HSTSSeconds (settings.HSTSYear) so browsers keep using HTTPS."})
		}
		if !a.Settings.SecureRedirect {
			results = append(results, CheckMessage{ID: "settings:secure_redirect", Severity: Warning, Message: "Enable SecureRedirect unless a proxy already redirects HTTP to HTTPS."})
		}
		if len(a.Settings.TrustedProxies) == 0 {
			results = append(results, CheckMessage{
				ID:       "settings:trusted_proxies",
				Severity: Warning,
				Message:  "CICADEL_TRUSTED_PROXIES is empty; Application.Run serves HTTP and ignores X-Forwarded-Proto without trusted proxies.",
				Hint:     "Set CICADEL_TRUSTED_PROXIES to your TLS-terminating proxy IPs or CIDRs so HTTPS detection, CSRF Origin checks, HSTS, and SecureRedirect work behind a reverse proxy.",
			})
		}
		if a.Settings.ContentSecurityPolicy == "" {
			results = append(results, CheckMessage{ID: "settings:csp", Severity: Warning, Message: "Set ContentSecurityPolicy (settings.DefaultContentSecurityPolicy) to limit injected content."})
		} else if raw, local, err := static.ParseURL(a.Settings.StaticURL); err == nil && !local && !strings.Contains(a.Settings.ContentSecurityPolicy, staticOrigin(raw)) {
			origin := staticOrigin(raw)
			results = append(results, CheckMessage{ID: "settings:csp_static", Severity: Warning, Message: "ContentSecurityPolicy does not allow the static origin " + origin + "."})
		}
		dbConfigs := a.Settings.DatabaseConfigs()
		dbNames := make([]string, 0, len(dbConfigs))
		for name := range dbConfigs {
			if name != "default" {
				dbNames = append(dbNames, name)
			}
		}
		slices.Sort(dbNames)
		dbNames = append([]string{"default"}, dbNames...)
		for _, name := range dbNames {
			rawURL := dbConfigs[name].URL
			if rawURL == "" {
				continue
			}
			sslmode, ok := postgresSSLMode(rawURL)
			if !ok || sslmode == "verify-full" {
				continue
			}
			id := "settings:database_tls"
			target := "DATABASE_URL"
			if name != "default" {
				id = "settings:database_tls:" + name
				target = fmt.Sprintf("Database alias %q", name)
			}
			msg := target + " does not require sslmode=verify-full for deployment."
			if sslmode == "disable" {
				msg = target + " disables TLS (sslmode=disable) for deployment."
			}
			results = append(results, CheckMessage{
				ID:       id,
				Severity: Warning,
				Message:  msg,
				Hint:     "Set sslmode=verify-full and require TLS 1.3 on the PostgreSQL server.",
			})
		}
		if u, err := url.Parse(a.Settings.CacheURL); err == nil && strings.EqualFold(u.Scheme, "redis") {
			results = append(results, CheckMessage{
				ID:       "settings:cache_tls",
				Severity: Warning,
				Message:  "CICADEL_CACHE_URL uses plaintext redis:// for deployment.",
				Hint:     "Use rediss:// so Redis cache and session traffic uses TLS 1.3.",
			})
		}
	}
	if a.UsesJobs() {
		registrations := make([]jobs.Registration, 0, len(a.installed))
		for _, app := range a.installed {
			registrations = append(registrations, jobs.Registration{App: app.Name, Jobs: app.Jobs})
		}
		if err := jobs.Check(registrations); err != nil {
			results = append(results, CheckMessage{ID: "jobs:workers", Severity: Error, Message: err.Error(), Hint: "Each River job kind must be registered by exactly one installed app.", cause: err})
		}
	}
	for _, app := range a.installed {
		if app.Settings != nil {
			if err := app.Settings.PackageErr(); err != nil {
				results = append(results, CheckMessage{ID: app.Name + ":settings:invalid", Severity: Error, Message: err.Error(), Hint: "Fix the named setting in project configuration or the environment.", cause: err})
			}
		}
		names := make([]string, 0, len(app.Checks))
		for name := range app.Checks {
			names = append(names, name)
		}
		slices.Sort(names)
		for _, name := range names {
			if err := ctx.Err(); err != nil {
				return results, err
			}
			if err := app.Checks[name](ctx); err != nil {
				results = append(results, CheckMessage{ID: app.Name + ":" + name, Severity: Error, Message: err.Error(), cause: err})
			}
		}
		names = nil
		for name := range app.SystemChecks {
			names = append(names, name)
		}
		slices.Sort(names)
		for _, name := range names {
			if err := ctx.Err(); err != nil {
				return results, err
			}
			check := app.SystemChecks[name]
			if check.Deployment && !deployment {
				continue
			}
			seen := map[string]bool{}
			for _, message := range check.Run(ctx) {
				if !contributionLabel.MatchString(message.ID) || seen[message.ID] || !message.Severity.Valid() || message.Message == "" {
					return results, fmt.Errorf("check %s:%s returned an invalid or duplicate diagnostic", app.Name, name)
				}
				seen[message.ID] = true
				message.ID = app.Name + ":" + name + ":" + message.ID
				results = append(results, message)
			}
		}
	}
	return results, ctx.Err()
}

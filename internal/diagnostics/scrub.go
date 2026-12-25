// Package diagnostics shares redaction and stack processing between development tools and error pages.
package diagnostics

import (
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/cicadalabsmv/cicadel/pkg/settings"
)

const secretNames = `secret|token|password|passwd|credential|api[_-]?key|private[_-]?key|database_url|cache_url|authorization|access[_-]?key|cookie|csrf|session|signature|auth|bearer|dsn`

var sensitive = regexp.MustCompile(`(?i)(?:` + secretNames + `|^(?:key|code|pass|sig)$)`)
var assignment = regexp.MustCompile(`(?im)([\w.-]*(?:` + secretNames + `|\bkey|\bpass|\bsig|\bcode)[\w.-]*["']?[ \t]*[:=]+)[^\n]*`)

func Sensitive(name string) bool { return sensitive.MatchString(name) }

// WithValues adds request-local secrets without changing the shared scrubber.
func (s SecretScrubber) WithValues(values ...string) SecretScrubber {
	s.literals = slices.Clone(s.literals)
	for _, v := range values {
		if v != "" {
			s.literals = append(s.literals, v)
		}
	}
	return newScrubber(s.literals)
}

// SecretScrubber masks credential literals and URL userinfo in diagnostic output.
type SecretScrubber struct {
	literals []string
	replacer *strings.Replacer
}

var urlUserInfoRe = regexp.MustCompile(`(?i)\b(postgres(?:ql)?|redis(?:s)?|amqps?|smtps?|https?)://[^/\s@]+@`)

// NewSecretScrubber collects sensitive environment and .env values under dir.
func NewSecretScrubber(dir string) SecretScrubber {
	var literals []string
	seen := map[string]bool{}
	addSecret := func(key, val string, dotenv bool) {
		// Skip empty and trivial boolean/flag env values (e.g. CICADEL_DEV_AUTH=1,
		// *_TOKEN_STORAGE=1, CICADEL_DEBUG=true) so literal replacement never
		// corrupts line numbers, status codes, or ordinary words in diagnostics.
		if val == "" || isTrivialFlagValue(val) {
			return
		}
		upper := strings.ToUpper(key)
		sensitive := dotenv || Sensitive(key) || strings.Contains(upper, "PASS") || strings.Contains(upper, "KEY")
		if sensitive || strings.HasSuffix(upper, "_URL") || strings.HasSuffix(upper, "_DSN") {
			if u, err := url.Parse(val); err == nil && u.User != nil {
				if pass, ok := u.User.Password(); ok && pass != "" && !seen[pass] {
					seen[pass] = true
					literals = append(literals, pass)
				}
			}
		}
		if !sensitive {
			return
		}
		if !seen[val] {
			seen[val] = true
			literals = append(literals, val)
		}
	}
	for _, entry := range os.Environ() {
		if k, v, ok := strings.Cut(entry, "="); ok {
			addSecret(k, v, false)
		}
	}
	if dir != "" {
		if data, err := os.ReadFile(filepath.Join(dir, ".env")); err == nil {
			for line := range strings.SplitSeq(string(data), "\n") {
				parsed, _ := settings.ParseDotenv([]byte(line))
				for k, v := range parsed {
					addSecret(k, v, true)
				}
			}
		}
	}
	return newScrubber(literals)
}

func isTrivialFlagValue(val string) bool {
	switch strings.ToLower(strings.TrimSpace(val)) {
	case "0", "1", "true", "false", "yes", "no", "on", "off":
		return true
	default:
		return false
	}
}

func newScrubber(literals []string) SecretScrubber {
	// Replace longer secrets first so substrings do not leave partial leaks.
	slices.SortFunc(literals, func(a, b string) int {
		if len(a) != len(b) {
			return len(b) - len(a)
		}
		return strings.Compare(a, b)
	})
	// A single pass prevents subsequent short literals expanding the marker.
	var pairs []string
	literals = slices.Compact(literals)
	for _, v := range literals {
		pairs = append(pairs, v, settings.Redacted)
	}
	return SecretScrubber{literals: literals, replacer: strings.NewReplacer(pairs...)}
}

// Scrub replaces sensitive URL credentials and secret values in text with settings.Redacted.
func (s SecretScrubber) Scrub(text string) string {
	if text == "" {
		return ""
	}
	out := text
	if s.replacer != nil {
		out = s.replacer.Replace(out)
	}
	out = urlUserInfoRe.ReplaceAllString(out, "$1://"+settings.Redacted+"@")
	return assignment.ReplaceAllString(out, "$1 "+settings.Redacted)
}

// ScrubJSON cleans decoded fields without corrupting JSON syntax or numbers.
func ScrubJSON(value any, clean func(string) string) any {
	return scrubFields(value, clean, false)
}

// ScrubReport keeps typed diagnostic codes and package setting descriptors
// in static CLI reports. Unstructured logs must use ScrubJSON instead.
func ScrubReport(value any, clean func(string) string) any {
	return scrubFields(value, clean, true)
}

func scrubFields(value any, clean func(string) string, report bool) any {
	switch v := value.(type) {
	case string:
		return clean(v)
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, x := range v {
			_, flag := x.(bool)
			_, setting := v["secret"].(bool)
			metadata := report && (k == "code" || flag && (k == "secret_key_configured" || k == "secret") || k == "key" && setting)
			if Sensitive(k) && !metadata {
				x = settings.Redacted
			}
			out[clean(k)] = scrubFields(x, clean, report)
		}
		return out
	case []any:
		for i, x := range v {
			v[i] = scrubFields(x, clean, report)
		}
	}
	return value
}

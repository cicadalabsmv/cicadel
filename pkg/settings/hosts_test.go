package settings

import (
	"strings"
	"testing"
)

func TestAllowedHostValidationAndMatching(t *testing.T) {
	for _, valid := range []string{
		"localhost",
		"example.com",
		"sub.example.com",
		".example.com",
		".sub.example.com",
		"127.0.0.1",
		"::1",
		"my_host.internal",
	} {
		if err := ValidateAllowedHost(valid); err != nil {
			t.Fatalf("ValidateAllowedHost(%q) failed: %v", valid, err)
		}
	}

	for _, invalid := range []string{
		"",
		".",
		"..",
		"..example.com",
		".example.com.",
		"example.com.",
		"*.example.com",
		"*",
		".127.0.0.1",
		".::1",
		"example.com:8080",
		"https://example.com",
		"example.com/path",
		"bad host",
		"-bad.example.com",
		"bad-.example.com",
		"example..com",
		"evil\r\n.com",
	} {
		if err := ValidateAllowedHost(invalid); err == nil {
			t.Fatalf("ValidateAllowedHost(%q) unexpectedly succeeded", invalid)
		}
	}

	allowed := []string{"app.example.com", ".tenant.example", "127.0.0.1", "::1"}
	for _, host := range []string{
		"app.example.com",
		"APP.EXAMPLE.COM",
		"app.example.com:8443",
		"tenant.example",
		"a.tenant.example",
		"a.b.tenant.example:443",
		"127.0.0.1:8000",
		"[::1]:8000",
		"[::1]",
		"::1",
	} {
		if !MatchAllowedHost(host, allowed) {
			t.Fatalf("MatchAllowedHost(%q) = false, want true", host)
		}
	}

	for _, host := range []string{
		"",
		"evil.test",
		"evil-tenant.example",
		"sub.app.example.com",
		"tenant.example.evil.com",
		"user@app.example.com",
		"app.example.com:badport",
		"[::1:8000",
		"app.example.com/evil",
	} {
		if MatchAllowedHost(host, allowed) {
			t.Fatalf("MatchAllowedHost(%q) = true, want false", host)
		}
	}
}

func FuzzAllowedHost(f *testing.F) {
	f.Add("example.com", "EXAMPLE.COM:443")
	f.Add(".example.com", "sub.example.com")
	f.Add(".example.com", "evil-example.com")
	f.Add("::1", "[::1]:8080")
	f.Add("*", "anything.test")
	f.Fuzz(func(t *testing.T, pattern, reqHost string) {
		err := ValidateAllowedHost(pattern)
		if err == nil && strings.ContainsAny(pattern, "/*\\ \t\r\n\x00") {
			t.Fatalf("ValidateAllowedHost accepted unsafe pattern %q", pattern)
		}
		if MatchAllowedHost(reqHost, []string{pattern}) && err != nil {
			t.Fatalf("MatchAllowedHost matched invalid pattern %q for %q", pattern, reqHost)
		}
	})
}

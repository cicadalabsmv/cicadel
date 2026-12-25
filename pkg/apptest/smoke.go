package apptest

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// SmokeOptions configures AssertSiteSmokeWithOptions.
type SmokeOptions struct {
	// MaxDepth limits link-following depth from the seed paths.
	// Depth 0 checks only the seed paths without following links.
	MaxDepth int
	// MaxPages limits the total number of internal pages fetched.
	// Zero or negative defaults to 100.
	MaxPages int
	// RequireTitle asserts every visited HTML page has a non-empty <title>.
	RequireTitle bool
	// RequireFormCSRF asserts every <form method="post"> includes a csrf_token input.
	RequireFormCSRF bool
	// IgnorePrefixes skips crawling URLs whose path begins with any listed prefix.
	IgnorePrefixes []string
}

// DefaultSmokeOptions returns the default options used by AssertSiteSmoke.
func DefaultSmokeOptions() SmokeOptions {
	return SmokeOptions{
		MaxDepth:        3,
		MaxPages:        100,
		RequireTitle:    true,
		RequireFormCSRF: true,
	}
}

// AssertSiteSmoke crawls same-origin <a href="..."> links starting from paths
// using DefaultSmokeOptions (MaxDepth=3, MaxPages=100, RequireTitle=true,
// RequireFormCSRF=true), asserting every visited internal page answers 200
// (or redirects internally to 200), has a non-empty <title>, and includes a
// csrf_token input in every POST form.
func AssertSiteSmoke(t testing.TB, client *Client, paths ...string) {
	t.Helper()
	AssertSiteSmokeWithOptions(t, client, DefaultSmokeOptions(), paths...)
}

// AssertSiteSmokeWithOptions crawls same-origin <a href="..."> links starting
// from paths according to opts.
func AssertSiteSmokeWithOptions(t testing.TB, client *Client, opts SmokeOptions, paths ...string) {
	t.Helper()
	if client == nil {
		t.Fatal("apptest.AssertSiteSmoke: Client is required")
	}
	if opts.MaxDepth < 0 {
		t.Fatal("apptest.AssertSiteSmoke: MaxDepth must not be negative")
	}
	if opts.MaxPages <= 0 {
		opts.MaxPages = 100
	}
	if len(paths) == 0 {
		paths = []string{"/"}
	}

	origin, _ := url.Parse("https://testserver")

	type queueItem struct {
		target string
		parsed *url.URL
		depth  int
	}

	seen := map[string]bool{}
	var queue []queueItem
	enqueue := func(base *url.URL, raw string, depth int) {
		target, resolved, ok, err := resolveSmokeURL(base, raw, opts.IgnorePrefixes)
		if err != nil {
			t.Errorf("invalid link %q on %s: %v", raw, base.RequestURI(), err)
			return
		}
		if !ok || seen[target] {
			return
		}
		seen[target] = true
		queue = append(queue, queueItem{target: target, parsed: resolved, depth: depth})
	}

	for _, p := range paths {
		enqueue(origin, p, 0)
	}

	visitedCount := 0
	for len(queue) > 0 && visitedCount < opts.MaxPages {
		item := queue[0]
		queue = queue[1:]
		visitedCount++

		res, finalTarget, finalURL, followable := fetchSmokePage(t, client, item.target, item.parsed, opts.IgnorePrefixes, seen)
		if !followable {
			continue
		}
		if res.HTTP.StatusCode != http.StatusOK {
			t.Errorf("GET %s: status = %d, want 200; body: %s", finalTarget, res.HTTP.StatusCode, excerpt(res.Body))
			continue
		}

		ct := strings.ToLower(res.HTTP.Header.Get("Content-Type"))
		isHTML := ct == "" || strings.Contains(ct, "text/html") || strings.Contains(ct, "application/xhtml+xml")
		if !isHTML {
			continue
		}

		info := scanHTML(res.Body)
		if opts.RequireTitle && strings.TrimSpace(info.Title) == "" {
			t.Errorf("GET %s: missing or empty <title>", finalTarget)
		}
		if opts.RequireFormCSRF {
			for _, form := range info.Forms {
				if form.Method == "post" && !form.HasCSRF {
					t.Errorf("GET %s: <form method=\"post\"> missing csrf_token input", finalTarget)
				}
			}
		}

		if item.depth < opts.MaxDepth {
			for _, href := range info.Links {
				enqueue(finalURL, href, item.depth+1)
			}
		}
	}
}

func fetchSmokePage(t testing.TB, client *Client, target string, parsed *url.URL, ignorePrefixes []string, seen map[string]bool) (*Response, string, *url.URL, bool) {
	t.Helper()
	const maxRedirects = 10
	chain := map[string]bool{target: true}
	curTarget := target
	curURL := parsed

	for hop := 0; hop <= maxRedirects; hop++ {
		res := client.Get(t, curTarget)
		code := res.HTTP.StatusCode
		if !isRedirectStatus(code) {
			return res, curTarget, curURL, true
		}
		loc := res.HTTP.Header.Get("Location")
		if loc == "" {
			t.Errorf("GET %s: redirect status %d missing Location header", curTarget, code)
			return res, curTarget, curURL, false
		}
		nextTarget, nextURL, ok, err := resolveSmokeURL(curURL, loc, ignorePrefixes)
		if err != nil {
			t.Errorf("GET %s: invalid redirect Location %q: %v", curTarget, loc, err)
			return res, curTarget, curURL, false
		}
		if !ok {
			// Redirected to external origin or ignored prefix.
			return res, curTarget, curURL, false
		}
		if chain[nextTarget] {
			t.Errorf("GET %s: redirect loop detected via %s", target, nextTarget)
			return res, curTarget, curURL, false
		}
		chain[nextTarget] = true
		seen[nextTarget] = true
		curTarget = nextTarget
		curURL = nextURL
	}
	t.Errorf("GET %s: exceeded %d redirects", target, maxRedirects)
	return nil, curTarget, curURL, false
}

func isRedirectStatus(code int) bool {
	return code == http.StatusMovedPermanently ||
		code == http.StatusFound ||
		code == http.StatusSeeOther ||
		code == http.StatusTemporaryRedirect ||
		code == http.StatusPermanentRedirect
}

func resolveSmokeURL(base *url.URL, raw string, ignorePrefixes []string) (string, *url.URL, bool, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return "", nil, false, nil
	}
	lower := strings.ToLower(trimmed)
	for _, scheme := range []string{"mailto:", "tel:", "javascript:", "data:", "blob:"} {
		if strings.HasPrefix(lower, scheme) {
			return "", nil, false, nil
		}
	}
	ref, err := url.Parse(trimmed)
	if err != nil {
		return "", nil, false, err
	}
	resolved := base.ResolveReference(ref)
	if resolved.Scheme != "https" || resolved.Host != "testserver" || resolved.User != nil {
		return "", nil, false, nil
	}
	resolved.Fragment = ""
	resolved.RawFragment = ""
	for _, prefix := range ignorePrefixes {
		if prefix != "" && strings.HasPrefix(resolved.Path, prefix) {
			return "", nil, false, nil
		}
	}
	return resolved.RequestURI(), resolved, true, nil
}

package e2e

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
)

// HealthOptions configures allowlists for negative-path E2E tests.
type HealthOptions struct {
	AllowConsoleErrors    bool
	AllowPageErrors       bool
	AllowStatus500        bool
	AllowNetworkFailures  bool
	FailOnFaviconError    bool
	IgnoreOverflow        bool
	IgnoreBrokenImages    bool
	IgnoreCSRFCheck       bool
	IgnoreDevErrorOverlay bool
}

// HealthViolation represents a single runtime or DOM health failure.
type HealthViolation struct {
	Kind   string `json:"kind"`
	Detail string `json:"detail"`
}

func (v HealthViolation) String() string {
	return fmt.Sprintf("[%s] %s", v.Kind, v.Detail)
}

// HealthMonitor attaches automatically to every Page to detect runtime errors,
// HTTP 5xx responses (recording pathname only), network failures, and DOM
// integrity issues while the page is open.
type HealthMonitor struct {
	page BrowserPage

	mu                     sync.Mutex
	opts                   HealthOptions
	consoleErrors          []string
	faviconConsoleErrors   []string
	pageErrors             []string
	status5xx              []string
	networkFailures        []string
	faviconNetworkFailures []string
	lastStatus             int
	lastHeaders            http.Header
	navigatedToApp         bool
	expectDeniedNav        bool
	unsub                  func()
}

func newHealthMonitor(bp BrowserPage, opts HealthOptions) *HealthMonitor {
	hm := &HealthMonitor{
		page:        bp,
		opts:        opts,
		lastHeaders: make(http.Header),
	}
	hm.unsub = bp.OnEvent(hm.handleEvent)
	return hm
}

func (h *HealthMonitor) close() {
	h.mu.Lock()
	unsub := h.unsub
	h.unsub = nil
	h.mu.Unlock()
	if unsub != nil {
		unsub()
	}
}

// SetOptions updates the allowlist options on this HealthMonitor.
func (h *HealthMonitor) SetOptions(opts HealthOptions) {
	h.mu.Lock()
	h.opts = opts
	h.mu.Unlock()
}

// Options returns the current HealthOptions.
func (h *HealthMonitor) Options() HealthOptions {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.opts
}

// Reset clears accumulated runtime errors (useful after deliberate negative actions).
func (h *HealthMonitor) Reset() {
	h.mu.Lock()
	h.consoleErrors = nil
	h.faviconConsoleErrors = nil
	h.pageErrors = nil
	h.status5xx = nil
	h.networkFailures = nil
	h.faviconNetworkFailures = nil
	h.mu.Unlock()
}

// LastResponse returns the last observed main-frame HTTP status code and headers.
func (h *HealthMonitor) LastResponse() (int, http.Header) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.lastStatus, h.lastHeaders.Clone()
}

// NavigatedToApp reports whether the page navigated to a real http(s) URL
// rather than remaining on about:blank.
func (h *HealthMonitor) NavigatedToApp() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.navigatedToApp
}

func (h *HealthMonitor) markNavigated(rawURL string) {
	if isAppURL(rawURL) {
		h.mu.Lock()
		h.navigatedToApp = true
		h.mu.Unlock()
	}
}

func (h *HealthMonitor) setExpectDeniedNav(enabled bool) {
	h.mu.Lock()
	h.expectDeniedNav = enabled
	h.mu.Unlock()
}

func isExpectedDeniedResourceLog(msg string) bool {
	if !strings.Contains(msg, "Failed to load resource: the server responded with a status of ") {
		return false
	}
	return strings.Contains(msg, "status of 401") ||
		strings.Contains(msg, "status of 403") ||
		strings.Contains(msg, "status of 404")
}

func eventPath(ev PageEvent) string {
	if p := strings.TrimSpace(ev.Path); p != "" {
		return sanitizeURLPath(p)
	}
	return sanitizeURLPath(ev.URL)
}

func isFaviconPath(path string) bool {
	return strings.EqualFold(strings.TrimSpace(path), "/favicon.ico")
}

func isFavicon404ConsoleError(ev PageEvent, msg string) bool {
	if !isFaviconPath(eventPath(ev)) {
		return false
	}
	return strings.Contains(msg, "Failed to load resource") && strings.Contains(msg, "404")
}

func (h *HealthMonitor) handleEvent(ev PageEvent) {
	h.mu.Lock()
	defer h.mu.Unlock()

	switch ev.Kind {
	case EventPageError:
		if msg := strings.TrimSpace(ev.Message); msg != "" {
			h.pageErrors = appendBounded(h.pageErrors, msg)
		}
	case EventConsoleError:
		if msg := strings.TrimSpace(ev.Message); msg != "" {
			if h.expectDeniedNav && isExpectedDeniedResourceLog(msg) {
				return
			}
			p := eventPath(ev)
			detail := msg
			if p != "" && !strings.Contains(detail, p) {
				detail = fmt.Sprintf("%s (%s)", detail, p)
			}
			if isFavicon404ConsoleError(ev, msg) {
				h.faviconConsoleErrors = appendBounded(h.faviconConsoleErrors, detail)
				return
			}
			h.consoleErrors = appendBounded(h.consoleErrors, detail)
		}
	case EventHTTPResponse:
		if ev.IsMainFrame {
			h.lastStatus = ev.Status
			hdr := make(http.Header, len(ev.Headers))
			for k, v := range ev.Headers {
				hdr.Set(k, v)
			}
			h.lastHeaders = hdr
			if isAppURL(ev.URL) {
				h.navigatedToApp = true
			}
		}
		if ev.Status >= 500 {
			// Record pathname ONLY — never query strings, tokens, or credentials.
			p := eventPath(ev)
			h.status5xx = appendBounded(h.status5xx, fmt.Sprintf("%d %s", ev.Status, p))
		}
	case EventNetworkFailed:
		if ev.Canceled || strings.EqualFold(ev.ErrorText, "net::ERR_ABORTED") {
			return
		}
		p := eventPath(ev)
		detail := strings.TrimSpace(ev.ErrorText)
		if p != "" {
			detail = strings.TrimSpace(detail + " " + p)
		}
		if detail != "" {
			if isFaviconPath(p) {
				h.faviconNetworkFailures = appendBounded(h.faviconNetworkFailures, detail)
				return
			}
			h.networkFailures = appendBounded(h.networkFailures, detail)
		}
	case EventFrameNavigated:
		if ev.IsMainFrame && isAppURL(ev.URL) {
			h.navigatedToApp = true
		}
	}
}

// RuntimeViolations returns only the runtime event violations collected so far
// (without executing DOM evaluation).
func (h *HealthMonitor) RuntimeViolations() []HealthViolation {
	h.mu.Lock()
	defer h.mu.Unlock()

	var out []HealthViolation
	if !h.opts.AllowPageErrors {
		for _, m := range h.pageErrors {
			out = append(out, HealthViolation{Kind: "page_error", Detail: m})
		}
	}
	if !h.opts.AllowConsoleErrors {
		for _, m := range h.consoleErrors {
			out = append(out, HealthViolation{Kind: "console_error", Detail: m})
		}
		if h.opts.FailOnFaviconError {
			for _, m := range h.faviconConsoleErrors {
				out = append(out, HealthViolation{Kind: "console_error", Detail: m})
			}
		}
	}
	if !h.opts.AllowStatus500 {
		for _, m := range h.status5xx {
			out = append(out, HealthViolation{Kind: "http_5xx", Detail: m})
		}
	}
	if !h.opts.AllowNetworkFailures {
		for _, m := range h.networkFailures {
			out = append(out, HealthViolation{Kind: "network_failure", Detail: m})
		}
		if h.opts.FailOnFaviconError {
			for _, m := range h.faviconNetworkFailures {
				out = append(out, HealthViolation{Kind: "network_failure", Detail: m})
			}
		}
	}
	return out
}

// Check runs all runtime health assertions PLUS live DOM checks (broken images,
// horizontal overflow, same-origin POST forms missing csrf_token, and Cicadel
// dev error overlays). Must be called while the page is still open.
func (h *HealthMonitor) Check(ctx context.Context) []HealthViolation {
	violations := h.RuntimeViolations()

	h.mu.Lock()
	opts := h.opts
	navigated := h.navigatedToApp
	h.mu.Unlock()

	if !navigated {
		if rawURL, err := h.page.URL(ctx); err == nil && isAppURL(rawURL) {
			navigated = true
		}
	}
	if !navigated {
		return violations
	}

	var domReport struct {
		BrokenImages     []string `json:"broken_images"`
		Overflow         bool     `json:"overflow"`
		ScrollWidth      int      `json:"scroll_width"`
		ClientWidth      int      `json:"client_width"`
		MissingCSRFForms []string `json:"missing_csrf_forms"`
		DevErrorOverlay  bool     `json:"dev_error_overlay"`
	}
	if err := h.page.Evaluate(ctx, domHealthCheckJS, &domReport); err != nil {
		return violations
	}

	if !opts.IgnoreBrokenImages {
		for _, src := range domReport.BrokenImages {
			violations = append(violations, HealthViolation{
				Kind:   "broken_image",
				Detail: src,
			})
		}
	}
	if !opts.IgnoreOverflow && domReport.Overflow {
		violations = append(violations, HealthViolation{
			Kind:   "horizontal_overflow",
			Detail: fmt.Sprintf("documentElement.scrollWidth (%d) > clientWidth (%d) + 1", domReport.ScrollWidth, domReport.ClientWidth),
		})
	}
	if !opts.IgnoreCSRFCheck {
		for _, action := range domReport.MissingCSRFForms {
			violations = append(violations, HealthViolation{
				Kind:   "missing_csrf_token",
				Detail: fmt.Sprintf("same-origin POST form %q missing <input name=\"csrf_token\">", action),
			})
		}
	}
	if !opts.IgnoreDevErrorOverlay && domReport.DevErrorOverlay {
		violations = append(violations, HealthViolation{
			Kind:   "dev_error_overlay",
			Detail: "Cicadel dev error overlay is present in DOM",
		})
	}
	return violations
}

const domHealthCheckJS = `(() => {
  const root = document.documentElement;
  const scrollWidth = root ? root.scrollWidth : 0;
  const clientWidth = root ? root.clientWidth : 0;
  const overflow = clientWidth > 0 && scrollWidth > clientWidth + 1;

  const brokenImages = Array.from(document.querySelectorAll('img'))
    .filter(img => img.complete && img.naturalWidth === 0)
    .slice(0, 64)
    .map(img => {
      try {
        return new URL(img.currentSrc || img.src, window.location.href).pathname;
      } catch {
        return 'invalid-image';
      }
    });

  const missingCSRF = [];
  for (const form of Array.from(document.querySelectorAll('form'))) {
    const method = (form.getAttribute('method') || form.method || 'get').toLowerCase();
    if (method !== 'post') continue;
    let sameOrigin = true;
    let actionPath = window.location.pathname;
    try {
      const actionAttr = form.getAttribute('action');
      const u = new URL(actionAttr || window.location.href, window.location.href);
      sameOrigin = u.origin === window.location.origin;
      actionPath = u.pathname;
    } catch {
      sameOrigin = true;
    }
    if (!sameOrigin) continue;
    const hasCSRF = Array.from(form.querySelectorAll('input[name]')).some(el => {
      const n = el.getAttribute('name');
      return (n === 'csrf_token' || n === 'csrfmiddlewaretoken' || n === '_csrf') && !el.disabled;
    });
    if (!hasCSRF) {
      missingCSRF.push(actionPath);
    }
  }

  const devOverlay = !!document.querySelector('[data-cicadel-error-overlay], #cicadel-dev-error');

  return {
    broken_images: brokenImages,
    overflow: overflow,
    scroll_width: scrollWidth,
    client_width: clientWidth,
    missing_csrf_forms: missingCSRF,
    dev_error_overlay: devOverlay
  };
})()`

// sanitizeURLPath extracts only the URL pathname (stripping query strings,
// fragments, credentials, and tokens) for safe diagnostics.
func sanitizeURLPath(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "/invalid-url"
	}
	if u.Path == "" {
		return "/"
	}
	return u.Path
}

func isAppURL(raw string) bool {
	raw = strings.TrimSpace(raw)
	return strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://")
}

func appendBounded(dst []string, val string) []string {
	if len(dst) >= 64 {
		return dst
	}
	if len(val) > 1024 {
		val = val[:1024]
	}
	return append(dst, val)
}

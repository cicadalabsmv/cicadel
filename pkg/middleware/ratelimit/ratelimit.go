// Package ratelimit limits how often a client may call a route, counting
// requests in the cache with atomic increments.
//
// A Limiter allows Limit requests per Window for each key. Keys default to the
// client IP address, which a cicadel.Application already resolves from
// X-Forwarded-For when the peer is listed in settings.TrustedProxies. Use Key
// to limit per user, per account name or per API token instead.
//
// Fixed windows are the default: counts reset at each multiple of Window.
// Sliding smooths the boundary burst by weighting the previous window's count.
//
// Every limited response carries RateLimit-Limit, RateLimit-Remaining,
// RateLimit-Reset and RateLimit-Policy headers; rejected requests get 429 Too
// Many Requests with Retry-After. Counters live in a cache.Client whose backend
// implements cache.Counter, such as cache.MemoryBackend. A memory backend
// counts per process: with several instances each one enforces its own limit.
package ratelimit

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/cache"
)

// Config describes one limit. Cache, Name, Limit and Window are required.
type Config struct {
	// Cache stores the counters. Its backend must implement cache.Counter.
	Cache *cache.Client
	// Name separates limiters that share a cache alias, such as "login".
	Name string
	// Limit is the number of requests allowed per Window and key.
	Limit int
	// Window is the counting period; at least one second.
	Window time.Duration
	// Sliding approximates a sliding window from the current and previous
	// fixed windows instead of resetting counts at each window boundary.
	Sliding bool
	// Key returns the identity to count and false to skip limiting the
	// request. Nil uses ByIP.
	Key func(*http.Request) (string, bool)
	// OnLimit writes the rejection. The rate-limit headers and Retry-After are
	// already set; nil writes a plain 429 Too Many Requests.
	OnLimit http.Handler
	// OnError handles a cache failure. Nil logs it and responds 503, so a
	// broken counter never silently disables the limit. Call next yourself
	// to fail open.
	OnError func(w http.ResponseWriter, r *http.Request, next http.Handler, err error)
	// Now returns the current time; nil uses time.Now. Tests set it.
	Now func() time.Time
}

// Result describes one counted request.
type Result struct {
	Allowed   bool
	Limit     int
	Remaining int
	// Reset is the time until the current window ends.
	Reset time.Duration
}

// RetryAfter is the whole number of seconds, at least one, until the window
// resets.
func (r Result) RetryAfter() int { return seconds(r.Reset) }

// Limiter counts requests against one Config. It is safe for concurrent use.
type Limiter struct {
	cfg      Config
	counters cache.CounterSeries
}

// New validates c and returns its Limiter.
func New(c Config) (*Limiter, error) {
	switch {
	case c.Cache == nil:
		return nil, errors.New("ratelimit: Cache is required")
	case c.Name == "":
		return nil, errors.New("ratelimit: Name is required")
	case c.Limit < 1:
		return nil, errors.New("ratelimit: Limit must be positive")
	case c.Window < time.Second:
		return nil, errors.New("ratelimit: Window must be at least one second")
	}
	if c.Key == nil {
		c.Key = ByIP
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	prefix := "ratelimit:" + strconv.Itoa(len(c.Name)) + ":" + c.Name + ":"
	return &Limiter{cfg: c, counters: c.Cache.CounterSeries(prefix)}, nil
}

// Allow counts one request for key and reports whether it is within the
// limit. Rejected requests are counted too, so a client that keeps retrying
// stays limited. Use it directly in a handler to limit by a value only the
// handler knows, such as the account name in a login form.
func (l *Limiter) Allow(ctx context.Context, key string) (Result, error) {
	c := &l.cfg
	now := c.Now()
	window := int64(c.Window)
	index := now.UnixNano() / window
	elapsed := time.Duration(now.UnixNano() - index*window)
	ttl := c.Window - elapsed
	if c.Sliding {
		ttl += c.Window // the next window weights this count
	}
	count, err := l.counters.Increment(ctx, key, index, 1, ttl)
	if err != nil {
		return Result{}, err
	}
	if c.Sliding {
		previous, ok, err := l.counters.Get(ctx, key, index-1)
		if err != nil {
			return Result{}, err
		}
		if ok {
			if n, err := strconv.ParseInt(string(previous), 10, 64); err == nil {
				count += n * int64(c.Window-elapsed) / window
			}
		}
	}
	remaining := int64(c.Limit) - count
	return Result{
		Allowed:   remaining >= 0,
		Limit:     c.Limit,
		Remaining: int(max(remaining, 0)),
		Reset:     c.Window - elapsed,
	}, nil
}

// Middleware limits every request that Key identifies. Use it on a route or
// in App.Middleware.
func (l *Limiter) Middleware(next http.Handler) http.Handler {
	limitHeader := strconv.Itoa(l.cfg.Limit)
	policy := limitHeader + ";w=" + strconv.Itoa(seconds(l.cfg.Window))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key, ok := l.cfg.Key(r)
		if !ok {
			next.ServeHTTP(w, r)
			return
		}
		result, err := l.Allow(r.Context(), key)
		if err != nil {
			if l.cfg.OnError != nil {
				l.cfg.OnError(w, r, next, err)
				return
			}
			slog.Error("rate limit unavailable", "limiter", l.cfg.Name, "error", err)
			http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
			return
		}
		h := w.Header()
		// Use canonical MIME keys and one request-owned array. Cap each
		// slice separately so Header.Add cannot overwrite a sibling.
		resetStr := strconv.Itoa(result.RetryAfter())
		values := [4]string{policy, limitHeader, strconv.Itoa(result.Remaining), resetStr}
		h["Ratelimit-Policy"] = values[0:1:1]
		h["Ratelimit-Limit"] = values[1:2:2]
		h["Ratelimit-Remaining"] = values[2:3:3]
		h["Ratelimit-Reset"] = values[3:4:4]
		if result.Allowed {
			next.ServeHTTP(w, r)
			return
		}
		h.Set("Retry-After", resetStr)
		if l.cfg.OnLimit != nil {
			l.cfg.OnLimit.ServeHTTP(w, r)
			return
		}
		http.Error(w, http.StatusText(http.StatusTooManyRequests), http.StatusTooManyRequests)
	})
}

// ByIP keys a request by its client address. Behind trusted proxies a
// cicadel.Application has already replaced RemoteAddr with the forwarded
// client. IPv6 clients are grouped by their /64 prefix, because one host
// usually controls a whole /64.
func ByIP(r *http.Request) (string, bool) {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return host, host != ""
	}
	if addr.Is4() {
		return host, true
	}
	addr = addr.Unmap()
	if addr.Is6() {
		prefix, _ := addr.Prefix(64)
		return prefix.String(), true
	}
	return addr.String(), true
}

func seconds(d time.Duration) int {
	return max(int((d+time.Second-1)/time.Second), 1)
}

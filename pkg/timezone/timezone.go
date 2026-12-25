// Package timezone provides explicit IANA time-zone helpers, DST-safe day
// boundaries for PostgreSQL timestamptz queries, and per-request location
// context without ever mutating global time.Local.
package timezone

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

const maxZoneNameLength = 128

// ErrInvalidZone reports a rejected, malformed, or unknown time-zone name.
var ErrInvalidZone = errors.New("timezone: invalid time zone")

var zoneCache sync.Map // map[string]*time.Location (valid zones only)

// Load validates and loads an explicit IANA time zone (or "UTC"). It rejects
// empty names, "Local" (in any case), overly long names (>128 bytes), control
// characters, whitespace, and path traversal characters. Valid locations are
// cached for concurrent reuse. Global time.Local is never modified.
func Load(name string) (*time.Location, error) {
	if err := validateName(name); err != nil {
		return nil, err
	}
	if name == "UTC" {
		return time.UTC, nil
	}
	if cached, ok := zoneCache.Load(name); ok {
		return cached.(*time.Location), nil
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, fmt.Errorf("%w: %q: %v", ErrInvalidZone, name, err)
	}
	actual, _ := zoneCache.LoadOrStore(name, loc)
	return actual.(*time.Location), nil
}

func validateName(name string) error {
	if name == "" || len(name) > maxZoneNameLength {
		return fmt.Errorf("%w: name must be 1 to %d bytes", ErrInvalidZone, maxZoneNameLength)
	}
	if strings.EqualFold(name, "local") {
		return fmt.Errorf("%w: %q is not permitted; use an explicit IANA zone or UTC", ErrInvalidZone, name)
	}
	if strings.HasPrefix(name, "/") || strings.HasSuffix(name, "/") || strings.Contains(name, "//") {
		return fmt.Errorf("%w: malformed path in %q", ErrInvalidZone, name)
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		isAlpha := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
		isDigit := c >= '0' && c <= '9'
		isPunct := c == '/' || c == '_' || c == '-' || c == '+'
		if !isAlpha && !isDigit && !isPunct {
			return fmt.Errorf("%w: invalid character in %q", ErrInvalidZone, name)
		}
	}
	return nil
}

// UTC normalizes a non-zero time to UTC while preserving the zero time.
func UTC(t time.Time) time.Time {
	if t.IsZero() {
		return t
	}
	return t.UTC()
}

// In converts a non-zero time to loc (defaulting nil to time.UTC) while
// preserving the zero time.
func In(t time.Time, loc *time.Location) time.Time {
	if t.IsZero() {
		return t
	}
	if loc == nil {
		loc = time.UTC
	}
	return t.In(loc)
}

// StartOfDay returns local midnight (00:00:00) for t's calendar date in loc,
// handling daylight-saving transitions. A nil loc defaults to time.UTC, and
// a zero time is returned unchanged.
func StartOfDay(t time.Time, loc *time.Location) time.Time {
	if t.IsZero() {
		return t
	}
	if loc == nil {
		loc = time.UTC
	}
	local := t.In(loc)
	y, m, d := local.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, loc)
}

// DayRange returns the half-open UTC interval [startUTC, endUTC) covering the
// entire calendar day (year, month, day) in loc. Because both endpoints are
// computed in loc before converting to UTC, 23-hour spring-forward days and
// 25-hour fall-back days have exact boundaries for PostgreSQL timestamptz
// range queries (WHERE col >= startUTC AND col < endUTC). A nil loc defaults
// to time.UTC.
func DayRange(year int, month time.Month, day int, loc *time.Location) (startUTC, endUTC time.Time) {
	if loc == nil {
		loc = time.UTC
	}
	start := time.Date(year, month, day, 0, 0, 0, 0, loc)
	end := time.Date(year, month, day+1, 0, 0, 0, 0, loc)
	return start.UTC(), end.UTC()
}

// ParseLocal parses a wall-clock timestamp string in loc (defaulting nil to
// time.UTC) and returns the corresponding UTC instant.
func ParseLocal(layout, value string, loc *time.Location) (time.Time, error) {
	if loc == nil {
		loc = time.UTC
	}
	t, err := time.ParseInLocation(layout, value, loc)
	if err != nil {
		return time.Time{}, err
	}
	return t.UTC(), nil
}

type locationKey struct{}

// WithLocation attaches loc to ctx. A nil loc explicitly binds time.UTC.
func WithLocation(ctx context.Context, loc *time.Location) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if loc == nil {
		loc = time.UTC
	}
	return context.WithValue(ctx, locationKey{}, loc)
}

// FromContext returns the time zone attached by WithLocation or Middleware,
// defaulting to time.UTC when unset.
func FromContext(ctx context.Context) *time.Location {
	if ctx != nil {
		if loc, ok := ctx.Value(locationKey{}).(*time.Location); ok && loc != nil {
			return loc
		}
	}
	return time.UTC
}

// Now returns the current time in the location stored on ctx (or time.UTC).
func Now(ctx context.Context) time.Time {
	return time.Now().In(FromContext(ctx))
}

// Middleware resolves a per-request *time.Location and attaches it to the
// request context. If resolve is nil, returns nil, or returns an error, the
// request falls back to time.UTC.
func Middleware(resolve func(*http.Request) (*time.Location, error)) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			loc := time.UTC
			if resolve != nil {
				if resolved, err := resolve(r); err == nil && resolved != nil {
					loc = resolved
				}
			}
			next.ServeHTTP(w, r.WithContext(WithLocation(r.Context(), loc)))
		})
	}
}

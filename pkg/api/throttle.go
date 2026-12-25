package api

import (
	"net/http"

	"github.com/cicadalabsmv/cicadel/pkg/middleware/ratelimit"
)

// IdentityAccessor decouples rate keys from the authentication package. The
// auth layer supplies verified IDs, never raw bearer token material.
type IdentityAccessor interface {
	UserID(*http.Request) (string, bool)
	TokenID(*http.Request) (string, bool)
}
type ThrottleKey string

const (
	ThrottleUser   ThrottleKey = "user"
	ThrottleToken  ThrottleKey = "token"
	ThrottleClient ThrottleKey = "client"
)

type ThrottleSpec struct {
	Key           ThrottleKey
	Limit         int
	WindowSeconds int
}

// Throttle wraps the existing ratelimit limiter. A missing user/token identity
// skips that key; authentication and permission checks remain separate.
type Throttle struct {
	Spec    ThrottleSpec
	Limiter *ratelimit.Limiter
}

func NewThrottle(cfg ratelimit.Config, kind ThrottleKey, identity IdentityAccessor) (*Throttle, error) {
	switch kind {
	case ThrottleClient:
		cfg.Key = ratelimit.ByIP
	case ThrottleUser:
		if identity == nil {
			return nil, &RequestError{Status: 500, Code: "configuration_error", Message: "Identity accessor required"}
		}
		cfg.Key = identity.UserID
	case ThrottleToken:
		if identity == nil {
			return nil, &RequestError{Status: 500, Code: "configuration_error", Message: "Identity accessor required"}
		}
		cfg.Key = identity.TokenID
	default:
		return nil, &RequestError{Status: 500, Code: "configuration_error", Message: "Invalid throttle key"}
	}
	cfg.OnLimit = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = Fail(w, 429, "rate_limited", "Too many requests", nil)
	})
	cfg.OnError = func(w http.ResponseWriter, r *http.Request, _ http.Handler, _ error) {
		_ = Fail(w, 503, "rate_limit_unavailable", "Rate limit unavailable", nil)
	}
	limiter, e := ratelimit.New(cfg)
	if e != nil {
		return nil, e
	}
	return &Throttle{Spec: ThrottleSpec{Key: kind, Limit: cfg.Limit, WindowSeconds: int(cfg.Window.Seconds())}, Limiter: limiter}, nil
}
func (t *Throttle) Wrap(next http.Handler) http.Handler {
	if t == nil || t.Limiter == nil {
		return next
	}
	return t.Limiter.Middleware(next)
}

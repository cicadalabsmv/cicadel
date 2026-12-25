package accounts

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/cicadalabsmv/cicadel/pkg/middleware/ratelimit"
)

// allowAttempt counts both identities, even when the first key is over the
// limit. Account identifiers are hashed by ratelimit before storage.
func allowAttempt(w http.ResponseWriter, r *http.Request, limiter *ratelimit.Limiter, account string) bool {
	if limiter == nil {
		return true
	}
	keys := []string{"account:" + strings.ToLower(strings.TrimSpace(account))}
	if ip, ok := ratelimit.ByIP(r); ok {
		keys = append(keys, "ip:"+ip)
	}
	allowed := true
	for _, key := range keys {
		result, err := limiter.Allow(r.Context(), key)
		if err != nil {
			http.Error(w, "Authentication unavailable", http.StatusServiceUnavailable)
			return false
		}
		if !result.Allowed {
			allowed = false
			w.Header().Set("Retry-After", strconv.Itoa(result.RetryAfter()))
		}
	}
	if !allowed {
		http.Error(w, "Too many attempts", http.StatusTooManyRequests)
	}
	return allowed
}

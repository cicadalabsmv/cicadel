package api

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/cicadalabsmv/cicadel/pkg/middleware/cors"
)

// PrefixCORS applies an existing validated CORS policy only to paths beneath
// prefix. Register OPTIONS in AllowedMethods and Content-Type/Authorization in
// AllowedHeaders as needed by the API clients.
func PrefixCORS(prefix string, policy *cors.Policy, next http.Handler) (http.Handler, error) {
	if prefix == "" || !strings.HasPrefix(prefix, "/") || !strings.HasSuffix(prefix, "/") || policy == nil || next == nil {
		return nil, fmt.Errorf("api: prefix, CORS policy and handler are required")
	}
	wrapped := policy.Middleware(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, prefix) {
			wrapped.ServeHTTP(w, r)
		} else {
			next.ServeHTTP(w, r)
		}
	}), nil
}

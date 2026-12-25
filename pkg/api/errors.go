package api

import (
	"net/http"

	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

// NotFound writes the 404 Error envelope:
//
//	{"code":"not_found","message":"Not found"}
//
// It is the handler ErrorRoutes installs for unknown API paths; call it from
// a handler that needs the same response.
func NotFound(w http.ResponseWriter, _ *http.Request) {
	_ = Fail(w, http.StatusNotFound, "not_found", "Not found", nil)
}

// MethodNotAllowed writes the 405 Error envelope:
//
//	{"code":"method_not_allowed","message":"Method not allowed"}
//
// It keeps an Allow header that is already set, as the router sets it for a
// urls.MethodNotAllowed fallback.
func MethodNotAllowed(w http.ResponseWriter, _ *http.Request) {
	_ = Fail(w, http.StatusMethodNotAllowed, "method_not_allowed", "Method not allowed", nil)
}

// ErrorRoutes returns the JSON fallback routes for an API prefix. Every
// request at or below prefix that the router cannot serve gets the Error
// envelope instead of the standard library's plain text: an unknown path and
// a path parameter its converter rejects answer 404 with code "not_found";
// a known path with the wrong method answers 405 with code
// "method_not_allowed" and the Allow header. Paths outside prefix are
// unaffected.
//
// The routes are named namespace:not-found and namespace:method-not-allowed
// (or without the prefix when namespace is empty). Add them to the routes of
// the app that owns the prefix:
//
//	routes = append(routes, api.ErrorRoutes("/api/v1/", "api")...)
//
// App middleware wraps them like the app's other routes, so CORS headers and
// request logging also cover these responses.
func ErrorRoutes(prefix, namespace string) []urls.Route {
	return urls.Include(prefix, namespace,
		urls.NotFound("/", "not-found", NotFound),
		urls.MethodNotAllowed("/", "method-not-allowed", MethodNotAllowed),
	)
}

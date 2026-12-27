package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRegistryAppRoutesMarkLoginNotRequiredAndEnforceAPIAuth(t *testing.T) {
	reg := NewRegistry()
	if err := reg.SetAuthenticators(Authenticator{
		Scheme:    "Bearer",
		Challenge: `Bearer realm="api"`,
		Authenticate: func(r *http.Request) (*Identity, error) {
			return nil, nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	if err := reg.Action(Route{
		Name:       "api:items:list",
		Method:     http.MethodGet,
		Path:       "/api/v1/items/",
		Permission: "items.view",
	}, ok); err != nil {
		t.Fatal(err)
	}
	if err := reg.Action(Route{
		Name:   "api:health",
		Method: http.MethodGet,
		Path:   "/api/v1/health",
		Public: true,
	}, ok); err != nil {
		t.Fatal(err)
	}

	appRoutes := reg.AppRoutes()
	if len(appRoutes) != 2 {
		t.Fatalf("got %d routes, want 2", len(appRoutes))
	}
	for _, r := range appRoutes {
		if !r.LoginNotRequired {
			t.Errorf("API route %q should set LoginNotRequired so browser LoginRequiredMiddleware delegates to pkg/api JSON auth", r.Name)
		}
	}

	router, err := reg.Router()
	if err != nil {
		t.Fatal(err)
	}
	for _, info := range router.Routes() {
		if !info.LoginNotRequired {
			t.Errorf("router route %q LoginNotRequired = false, want true", info.Name)
		}
	}

	// Protected API route still fails closed with JSON 401 when unauthenticated.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/items/", nil)
	req.Header.Set("Accept", "application/json")
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated protected API route got %d, want 401", rec.Code)
	}
}

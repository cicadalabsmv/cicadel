package accountstest

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/contrib/accounts"
)

// SessionBearer authenticates a real test user and returns per-request headers.
func SessionBearer(t testing.TB, service interface {
	Login(context.Context, string, string) (string, error)
}, username, password string) http.Header {
	t.Helper()
	token, err := service.Login(t.Context(), username, password)
	if err != nil {
		t.Fatal(err)
	}
	return apptest.BearerHeaders(token)
}

// ScopedToken creates a real API token and revokes it at cleanup.
func ScopedToken(t testing.TB, service interface {
	CreateAPIToken(context.Context, int64, string, []string, *time.Time) (accounts.APITokenInfo, string, error)
	RevokeAPIToken(context.Context, int64, string) error
}, userID int64, scopes ...string) http.Header {
	t.Helper()
	info, secret, err := service.CreateAPIToken(t.Context(), userID, "test token", scopes, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := service.RevokeAPIToken(context.Background(), userID, info.ID); err != nil {
			t.Error(err)
		}
	})
	return apptest.BearerHeaders(secret)
}

// TokenFor grants perms to user via Grant and mints a matching scoped Bearer
// token via ScopedToken in one call. Both the grants and the token are revoked
// during test cleanup.
func TokenFor(t testing.TB, svc *accounts.Service, user *accounts.User, perms ...string) http.Header {
	t.Helper()
	if svc == nil {
		t.Fatal("accountstest: accounts service is required")
	}
	if user == nil {
		t.Fatal("accountstest: user is required")
	}
	Grant(t, svc, user.ID, perms...)
	return ScopedToken(t, svc, user.ID, perms...)
}

// CookieLogin signs in through the browser page using an in-process
// *apptest.Client (such as from apptest.StartProject or apptest.NewClient) and
// stores the session cookie in client's cookie jar. Subsequent unsafe JSON
// requests should use apptest.JSONWithCSRF.
//
// For a standard *http.Client targeting an httptest.Server origin, use Login.
func CookieLogin(t testing.TB, client *apptest.Client, username, password string) {
	t.Helper()
	res := client.SubmitForm(t, "/accounts/login", "/accounts/login", map[string][]string{"username": {username}, "password": {password}})
	if res.HTTP.StatusCode != http.StatusSeeOther && res.HTTP.StatusCode != http.StatusOK {
		t.Fatalf("cookie login: HTTP %d: %s", res.HTTP.StatusCode, res.Body)
	}
}

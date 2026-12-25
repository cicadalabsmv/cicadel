package accountstest_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/alexedwards/scs/v2/memstore"
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/contrib/accounts"
	"github.com/cicadalabsmv/cicadel/contrib/accounts/accountstest"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/pkg/security"
)

func TestTokenFor(t *testing.T) {
	t.Parallel()
	fixture := apptest.NewDatabase(t)
	service, err := accounts.New(accounts.Options{DB: fixture.DB, Cost: 10})
	if err != nil {
		t.Fatal(err)
	}
	sessions := security.NewSessions(memstore.NewWithCleanupInterval(0), true)
	browser, err := service.Browser(sessions)
	if err != nil {
		t.Fatal(err)
	}
	auth, err := browser.HTMLApp(accounts.Pages{})
	if err != nil {
		t.Fatal(err)
	}
	app := apptest.New(t, apptest.Settings(), []cicadel.App{auth})
	if err := (management.Manager{App: app, DB: fixture.DB}).Run(t.Context(), []string{"migrate"}); err != nil {
		t.Fatal(err)
	}
	if err := service.SyncPermissions(t.Context(), "todos", []string{"todos_todo"}, nil); err != nil {
		t.Fatal(err)
	}
	user, err := service.CreateUser(t.Context(), accounts.UserInput{
		Username: "api-user",
		Email:    "api-user@example.com",
		Password: "strong-password-1",
	})
	if err != nil {
		t.Fatal(err)
	}

	headers := accountstest.TokenFor(t, service, &user, "todos_todo.view", "todos_todo.add")
	authHeader := headers.Get("Authorization")
	if !strings.HasPrefix(authHeader, "Bearer cat_") {
		t.Fatalf("unexpected Authorization header: %q", authHeader)
	}
	secret := strings.TrimPrefix(authHeader, "Bearer ")

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/todos/", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+secret)

	id, err := service.APIBearer().Authenticate(req)
	if err != nil {
		t.Fatalf("APIBearer authenticate: %v", err)
	}
	if id == nil || id.User != user.ID {
		t.Fatalf("unexpected identity: %+v", id)
	}
	if ok, err := id.Permission(t.Context(), "todos_todo.add"); err != nil || !ok {
		t.Fatalf("expected granted permission todos_todo.add, got ok=%v err=%v", ok, err)
	}
	if ok, err := id.Permission(t.Context(), "todos_todo.delete"); err != nil || ok {
		t.Fatalf("expected ungranted permission todos_todo.delete, got ok=%v err=%v", ok, err)
	}
}

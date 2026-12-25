package accounts

import (
	"context"
	"errors"
	"testing"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"golang.org/x/crypto/bcrypt"
)

// TestReleasedUsernameSemanticsSurviveUpgrade upgrades an installation that
// holds usernames differing only by case, which v0.5.3 allowed. Every
// recorded migration must apply and verify, and by default usernames keep the
// released exact semantics. CaseInsensitiveUsernames is an opt-in that never
// signs in to the wrong one of two case variants.
func TestReleasedUsernameSemanticsSurviveUpgrade(t *testing.T) {
	f := postgres.New(t)
	var recovered []string
	s, err := New(Options{DB: f.DB, Cost: 10, DeliverRecovery: func(_ context.Context, u User, _ string) error {
		recovered = append(recovered, u.Username)
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	app, err := cicadel.New(apptest.Settings(), []cicadel.App{s.App()})
	if err != nil {
		t.Fatal(err)
	}
	manager := management.Manager{App: app, DB: f.DB}
	// The v0.5.3 schema ends at migration 004.
	if err := manager.Run(t.Context(), []string{"migrate", "--target", "accounts=4"}); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ username, password string }{{"Alice", "upper-password-1"}, {"alice", "lower-password-1"}, {" Bob", "bob-password-1"}} {
		hash, err := bcrypt.GenerateFromPassword([]byte(row.password), 10)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.DB.Exec("INSERT INTO accounts_users(username,password_hash) VALUES(?,?)", row.username, string(hash)).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := manager.Run(t.Context(), []string{"migrate"}); err != nil {
		t.Fatalf("upgrade with case-variant usernames: %v", err)
	}
	if err := manager.Run(t.Context(), []string{"migrate", "verify"}); err != nil {
		t.Fatal(err)
	}
	ctx := app.Context(t.Context())
	signIn := func(s *Service, username, password string) (string, error) {
		t.Helper()
		u, err := s.Authenticate(ctx, username, password)
		return u.Username, err
	}

	// Default: the released exact semantics.
	for _, c := range []struct{ username, password, want string }{{"Alice", "upper-password-1", "Alice"}, {"alice", "lower-password-1", "alice"}, {" Bob", "bob-password-1", " Bob"}} {
		if got, err := signIn(s, c.username, c.password); err != nil || got != c.want {
			t.Fatalf("exact sign-in %q = %q, %v", c.username, got, err)
		}
	}
	for _, c := range []struct{ username, password string }{{"ALICE", "upper-password-1"}, {"Bob", "bob-password-1"}} {
		if _, err := signIn(s, c.username, c.password); !errors.Is(err, ErrCredentials) {
			t.Fatalf("released exact matching changed for %q: %v", c.username, err)
		}
	}
	created, err := s.Create(ctx, "Carol", "carol-password-1")
	if err != nil || created.Username != "Carol" {
		t.Fatalf("Create changed the given username: %q, %v", created.Username, err)
	}
	if _, err := s.Create(ctx, "carol", "carol-password-2"); err != nil {
		t.Fatalf("case variant refused without the opt-in: %v", err)
	}
	if err := s.RequestRecovery(ctx, "ALICE"); err != nil || len(recovered) != 0 {
		t.Fatalf("recovery matched a different case: %v %v", recovered, err)
	}
	if err := s.RequestRecovery(ctx, "Alice"); err != nil || len(recovered) != 1 || recovered[0] != "Alice" {
		t.Fatalf("recovery = %v, %v", recovered, err)
	}

	// Opt-in: new usernames are normalized and unique ignoring case; an exact
	// match still wins and an ambiguous case-folded match is refused.
	ci, err := New(Options{DB: f.DB, Cost: 10, CaseInsensitiveUsernames: true})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := signIn(ci, "Alice", "upper-password-1"); err != nil || got != "Alice" {
		t.Fatalf("exact match under the opt-in = %q, %v", got, err)
	}
	if _, err := signIn(ci, "ALICE", "upper-password-1"); !errors.Is(err, ErrCredentials) {
		t.Fatalf("ambiguous case-folded username signed in: %v", err)
	}
	if got, err := signIn(ci, "bob", "bob-password-1"); err != nil || got != " Bob" {
		t.Fatalf("unique case-folded match = %q, %v", got, err)
	}
	dave, err := ci.CreateUser(ctx, UserInput{Username: " Dave ", Password: "dave-password-1"})
	if err != nil || dave.Username != "dave" {
		t.Fatalf("opt-in normalization = %q, %v", dave.Username, err)
	}
	if _, err := ci.Create(ctx, "DAVE", "dave-password-2"); err == nil {
		t.Fatal("case-folded duplicate accepted under the opt-in")
	}
	if got, err := signIn(ci, " DAVE ", "dave-password-1"); err != nil || got != "dave" {
		t.Fatalf("case-insensitive sign-in = %q, %v", got, err)
	}
}

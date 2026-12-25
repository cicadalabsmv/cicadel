package accounts

import (
	"context"
	"errors"
	"testing"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/management"
)

// TestDisableAndResetRevokeAPITokens: disabling revokes API tokens for good, so
// re-enabling cannot revive them, and a password reset (the recovery path
// after a compromise) revokes them too. A password change by a signed-in user
// keeps the user's integrations.
func TestDisableAndResetRevokeAPITokens(t *testing.T) {
	f := postgres.New(t)
	var recovery string
	s, err := New(Options{DB: f.DB, Cost: 10, DeliverRecovery: func(_ context.Context, _ User, raw string) error { recovery = raw; return nil }})
	if err != nil {
		t.Fatal(err)
	}
	app, err := cicadel.New(apptest.Settings(), []cicadel.App{s.App()})
	if err != nil {
		t.Fatal(err)
	}
	if err = (management.Manager{App: app, DB: f.DB}).Run(t.Context(), []string{"migrate"}); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	u, err := s.Create(ctx, "owner", "owner-password-1")
	if err != nil {
		t.Fatal(err)
	}
	mint := func() string {
		t.Helper()
		_, secret, err := s.CreateAPIToken(ctx, u.ID, "integration", []string{"*"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.VerifyAPIToken(ctx, secret); err != nil {
			t.Fatal("fresh token rejected", err)
		}
		return secret
	}

	beforeDisable := mint()
	if err := s.SetActive(ctx, u.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := s.SetActive(ctx, u.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.VerifyAPIToken(ctx, beforeDisable); !errors.Is(err, ErrCredentials) {
		t.Fatalf("API token revived by re-enabling the account: %v", err)
	}

	beforeChange := mint()
	if err := s.ChangePassword(ctx, u.ID, "owner-password-1", "owner-password-2"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.VerifyAPIToken(ctx, beforeChange); err != nil {
		t.Fatalf("password change revoked the user's API token: %v", err)
	}

	beforeReset := mint()
	if err := s.RequestRecovery(ctx, "owner"); err != nil || recovery == "" {
		t.Fatal(recovery, err)
	}
	if err := s.ResetPassword(ctx, recovery, "owner-password-3"); err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{beforeChange, beforeReset} {
		if _, _, err := s.VerifyAPIToken(ctx, secret); !errors.Is(err, ErrCredentials) {
			t.Fatalf("API token survived a password reset: %v", err)
		}
	}
}

// TestAPITokenRevocationByOtherUsers: the staff flag only admits a user to the
// admin site; it never lets them revoke another user's token. Superusers may.
func TestAPITokenRevocationByOtherUsers(t *testing.T) {
	f := postgres.New(t)
	s, err := New(Options{DB: f.DB, Cost: 10})
	if err != nil {
		t.Fatal(err)
	}
	app, err := cicadel.New(apptest.Settings(), []cicadel.App{s.App()})
	if err != nil {
		t.Fatal(err)
	}
	if err = (management.Manager{App: app, DB: f.DB}).Run(t.Context(), []string{"migrate"}); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	user := func(name string, staff, superuser bool) User {
		t.Helper()
		u, err := s.CreateUser(ctx, UserInput{Username: name, Password: name + "-password-1", Staff: staff, Superuser: superuser})
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	owner, staff, root := user("owner", false, false), user("staff", true, false), user("root", false, true)
	token := func(u User) string {
		t.Helper()
		info, _, err := s.CreateAPIToken(ctx, u.ID, "integration", []string{"*"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return info.ID
	}
	rootToken, ownerToken := token(root), token(owner)
	for _, id := range []string{rootToken, ownerToken} {
		if err := s.RevokeAPIToken(ctx, staff.ID, id); err == nil {
			t.Fatalf("staff revoked another user's token %s", id)
		}
	}
	if err := s.RevokeAPIToken(ctx, root.ID, ownerToken); err != nil {
		t.Fatalf("superuser revoke: %v", err)
	}
	if err := s.RevokeAPIToken(ctx, owner.ID, token(owner)); err != nil {
		t.Fatalf("owner revoke: %v", err)
	}
	if err := s.RevokeAPIToken(ctx, root.ID, rootToken); err != nil {
		t.Fatalf("superuser revoking own token: %v", err)
	}
}

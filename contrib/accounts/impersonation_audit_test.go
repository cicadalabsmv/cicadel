package accounts

import (
	"context"
	"testing"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/management"
)

// TestEveryEndOfAnImpersonationSessionIsAudited: whatever removes the
// impersonation session (expiry and cleanup, sign out everywhere, session
// revocation, password change or reset, a grant change, or a direct delete
// caught by cleanup), the audit record gets its end time.
func TestEveryEndOfAnImpersonationSessionIsAudited(t *testing.T) {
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
	ctx := app.Context(t.Context())
	root, err := s.CreateUser(ctx, UserInput{Username: "root", Password: "root-password-1", Superuser: true})
	if err != nil {
		t.Fatal(err)
	}
	alice, err := s.Create(ctx, "alice", "alice-password-1")
	if err != nil {
		t.Fatal(err)
	}
	password := "alice-password-1"
	for name, end := range map[string]func(raw string){
		"expiry and cleanup": func(raw string) {
			f.DB.Exec("UPDATE accounts_sessions SET expires=now()-interval '1 second' WHERE token=?", digest(raw))
			if err := s.Cleanup(ctx); err != nil {
				t.Fatal(err)
			}
		},
		"sign out everywhere": func(string) {
			if err := s.Revoke(ctx, alice.ID); err != nil {
				t.Fatal(err)
			}
		},
		"session revocation": func(raw string) {
			if err := s.RevokeSession(ctx, alice.ID, digest(raw)); err != nil {
				t.Fatal(err)
			}
		},
		"password change": func(string) {
			if err := s.ChangePassword(ctx, alice.ID, password, password+"x"); err != nil {
				t.Fatal(err)
			}
			password += "x"
		},
		"password reset": func(string) {
			if err := s.RequestRecovery(ctx, "alice"); err != nil {
				t.Fatal(err)
			}
			if err := s.ResetPassword(ctx, recovery, password+"y"); err != nil {
				t.Fatal(err)
			}
			password += "y"
		},
		"grant change": func(string) {
			if err := s.GrantUser(ctx, alice.ID, "notes.view"); err != nil {
				t.Fatal(err)
			}
			if err := s.DenyUser(ctx, alice.ID, "notes.view"); err != nil {
				t.Fatal(err)
			}
		},
		"direct delete then cleanup": func(raw string) {
			f.DB.Exec("DELETE FROM accounts_sessions WHERE token=?", digest(raw))
			if err := s.Cleanup(ctx); err != nil {
				t.Fatal(err)
			}
		},
	} {
		raw, record, err := s.Impersonate(ctx, root.ID, alice.ID, "audit: "+name)
		if err != nil {
			t.Fatal(name, err)
		}
		end(raw)
		var ended bool
		if err := f.DB.Raw("SELECT ended IS NOT NULL FROM accounts_impersonations WHERE id=?", record.ID).Scan(&ended).Error; err != nil || !ended {
			t.Errorf("%s: impersonation %d still open in the audit trail (%v)", name, record.ID, err)
		}
	}
}

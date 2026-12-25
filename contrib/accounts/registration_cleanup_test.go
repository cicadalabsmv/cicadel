package accounts

import (
	"context"
	"sync"
	"testing"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/events"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/pkg/signing"
)

// TestPendingRegistrationsDoNotBlockCleanup: UserCreated fires when a
// registration is verified, so application profile rows are not created for
// pending registrations; and if an application row does reference an expired
// pending registration, cleanup skips that one row and still finishes the
// rest, including expired API tokens.
func TestPendingRegistrationsDoNotBlockCleanup(t *testing.T) {
	f := postgres.New(t)
	keys, err := signing.NewKeyring(signing.Keys{Current: signing.GenerateKey()})
	if err != nil {
		t.Fatal(err)
	}
	signer, err := keys.Signer("accounts:verify-email")
	if err != nil {
		t.Fatal(err)
	}
	box := &registrationMailbox{}
	s, err := New(Options{DB: f.DB, Cost: 10, RegistrationEnabled: true, VerificationSigner: signer,
		DeliverVerification:   func(_ context.Context, _ User, raw string) error { box.links = append(box.links, raw); return nil },
		NotifyExistingAccount: func(context.Context, User) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var created []string
	profiles := cicadel.App{Name: "profiles", DependsOn: []string{"accounts"}, Subscriptions: []events.Subscription{
		UserCreated.Handle(func(_ context.Context, e UserCreation) error {
			mu.Lock()
			defer mu.Unlock()
			created = append(created, e.User.Username)
			return e.Tx.Exec("INSERT INTO cleanup_profiles(user_id) VALUES (?)", e.User.ID).Error
		}),
	}}
	app, err := cicadel.New(apptest.Settings(), []cicadel.App{s.App(), profiles})
	if err != nil {
		t.Fatal(err)
	}
	if err = (management.Manager{App: app, DB: f.DB}).Run(t.Context(), []string{"migrate"}); err != nil {
		t.Fatal(err)
	}
	// A profile table with an ordinary (NO ACTION) foreign key to users.
	if err := f.DB.Exec("CREATE TABLE cleanup_profiles (user_id bigint NOT NULL REFERENCES accounts_users(id))").Error; err != nil {
		t.Fatal(err)
	}
	ctx := app.Context(t.Context())

	// Registering does not announce a created user; verifying does.
	if err := s.Register(ctx, "verified@example.com", ownerPassword); err != nil {
		t.Fatal(err)
	}
	if len(created) != 0 {
		t.Fatalf("UserCreated fired for a pending registration: %v", created)
	}
	if err := s.VerifyEmail(ctx, box.last(t), ownerPassword); err != nil {
		t.Fatal(err)
	}
	if len(created) != 1 || created[0] != "verified@example.com" {
		t.Fatalf("UserCreated after verification = %v", created)
	}
	// Operator-created users still announce creation immediately.
	owner, err := s.Create(ctx, "owner", ownerPassword)
	if err != nil || len(created) != 2 {
		t.Fatalf("Create: %v, events %v", err, created)
	}

	// Two expired pending registrations; the application references one.
	for _, address := range []string{"blocked@example.com", "free@example.com"} {
		if err := s.Register(ctx, address, attackerPassword); err != nil {
			t.Fatal(err)
		}
	}
	f.DB.Exec("INSERT INTO cleanup_profiles(user_id) SELECT id FROM accounts_users WHERE username='blocked@example.com'")
	f.DB.Exec("UPDATE accounts_users SET registration_expires=now()-interval '1 second' WHERE NOT active")
	// And an expired API token.
	if _, _, err := s.CreateAPIToken(ctx, owner.ID, "old", []string{"*"}, nil); err != nil {
		t.Fatal(err)
	}
	f.DB.Exec("UPDATE accounts_api_tokens SET expires_at=now()-interval '1 second'")

	cleanupErr := s.Cleanup(ctx)
	var remaining []string
	f.DB.Raw("SELECT username FROM accounts_users WHERE NOT active ORDER BY username").Scan(&remaining)
	if len(remaining) != 1 || remaining[0] != "blocked@example.com" {
		t.Fatalf("cleanup left pending registrations %v (error %v)", remaining, cleanupErr)
	}
	var tokens int64
	f.DB.Raw("SELECT count(*) FROM accounts_api_tokens").Scan(&tokens)
	if tokens != 0 {
		t.Fatalf("a blocked registration stopped expired API token removal (error %v)", cleanupErr)
	}
	if cleanupErr == nil {
		t.Fatal("cleanup did not report the registration it could not remove")
	}
}

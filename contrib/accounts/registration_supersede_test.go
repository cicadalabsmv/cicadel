package accounts

import (
	"context"
	"errors"
	"testing"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/pkg/signing"
	"gorm.io/gorm"
)

func newSupersedeService(t *testing.T) (*Service, *registrationMailbox, *string, *gorm.DB) {
	t.Helper()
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
	var change string
	s, err := New(Options{DB: f.DB, Cost: 10, RegistrationEnabled: true, VerificationSigner: signer,
		DeliverVerification:   func(_ context.Context, _ User, raw string) error { box.links = append(box.links, raw); return nil },
		NotifyExistingAccount: func(_ context.Context, u User) error { box.notices = append(box.notices, u.Username); return nil },
		DeliverEmailChange:    func(_ context.Context, _ User, _ string, raw string) error { change = raw; return nil },
		NotifyOldEmail:        func(context.Context, User, string) error { return nil },
		LinkVerifiedEmail:     true, SocialSignup: true})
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
	return s, box, &change, f.DB
}

// TestPendingRegistrationCannotBeRenewedForever: re-registering never extends
// a pending registration's expiry; once it expires, the next registration
// starts afresh.
func TestPendingRegistrationCannotBeRenewedForever(t *testing.T) {
	s, box, db := newRegistrationService(t)
	if err := s.Register(t.Context(), victim, attackerPassword); err != nil {
		t.Fatal(err)
	}
	var first struct {
		ID                  int64
		RegistrationExpires string
	}
	db.Raw("SELECT id, registration_expires::text FROM accounts_users").Scan(&first)
	for range 3 {
		if err := s.Register(t.Context(), victim, attackerPassword); err != nil {
			t.Fatal(err)
		}
		if err := s.ResendVerification(t.Context(), victim); err != nil {
			t.Fatal(err)
		}
	}
	var expires string
	db.Raw("SELECT registration_expires::text FROM accounts_users WHERE id=?", first.ID).Scan(&expires)
	if expires != first.RegistrationExpires {
		t.Fatalf("re-registration renewed the pending row: %s -> %s", first.RegistrationExpires, expires)
	}
	var lateClaims int64
	db.Raw("SELECT count(*) FROM accounts_verifications WHERE user_id=? AND expires > ?::timestamptz", first.ID, first.RegistrationExpires).Scan(&lateClaims)
	if lateClaims != 0 {
		t.Fatalf("%d claims outlive their registration", lateClaims)
	}
	// After expiry, registering starts a fresh registration for the owner.
	db.Exec("UPDATE accounts_users SET registration_expires=now()-interval '1 second' WHERE id=?", first.ID)
	if err := s.Register(t.Context(), victim, ownerPassword); err != nil {
		t.Fatal(err)
	}
	var current int64
	db.Raw("SELECT id FROM accounts_users").Scan(&current)
	if current == first.ID {
		t.Fatal("an expired registration was reused")
	}
	if err := s.VerifyEmail(t.Context(), box.last(t), ownerPassword); err != nil {
		t.Fatal(err)
	}
	requireOnlyOwnerPassword(t, s)
}

// TestVerifiedOIDCSupersedesPendingRegistration: the address owner signing in
// with a provider-verified email is not blocked by someone else's pending
// registration of that address.
func TestVerifiedOIDCSupersedesPendingRegistration(t *testing.T) {
	s, box, _, db := newSupersedeService(t)
	if err := s.Register(t.Context(), victim, attackerPassword); err != nil {
		t.Fatal(err)
	}
	attackerLink := box.last(t)
	raw, err := s.LoginIdentity(t.Context(), Identity{Provider: "google", Subject: "owner-1", Email: victim, EmailVerified: true})
	if err != nil {
		t.Fatalf("pending registration blocked verified OIDC sign-in: %v", err)
	}
	u, err := s.Current(t.Context(), raw)
	if err != nil || !u.Active || u.Email != victim {
		t.Fatalf("OIDC account = %+v, %v", u, err)
	}
	if err := s.VerifyEmail(t.Context(), attackerLink, attackerPassword); !errors.Is(err, ErrCredentials) {
		t.Fatalf("superseded registration still verifies: %v", err)
	}
	var count int64
	db.Raw("SELECT count(*) FROM accounts_users").Scan(&count)
	if count != 1 {
		t.Fatalf("%d accounts hold the address", count)
	}
}

// TestEmailChangeSupersedesPendingRegistration: confirming an email change
// proves control of the address, so a pending registration of it gives way.
func TestEmailChangeSupersedesPendingRegistration(t *testing.T) {
	s, box, change, _ := newSupersedeService(t)
	if _, err := s.CreateUser(t.Context(), UserInput{Username: "owner", Email: "owner-old@example.com", Password: ownerPassword}); err != nil {
		t.Fatal(err)
	}
	if err := s.Register(t.Context(), victim, attackerPassword); err != nil {
		t.Fatal(err)
	}
	attackerLink := box.last(t)
	raw, err := s.Login(t.Context(), "owner", ownerPassword)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RequestEmailChange(t.Context(), raw, victim); err != nil {
		t.Fatal(err)
	}
	if err := s.ConfirmEmailChange(t.Context(), *change); err != nil {
		t.Fatalf("pending registration blocked the email change: %v", err)
	}
	if u, err := s.Current(t.Context(), raw); err != nil || u.Email != victim {
		t.Fatalf("email after change = %q, %v", u.Email, err)
	}
	if err := s.VerifyEmail(t.Context(), attackerLink, attackerPassword); !errors.Is(err, ErrCredentials) {
		t.Fatalf("superseded registration still verifies: %v", err)
	}
}

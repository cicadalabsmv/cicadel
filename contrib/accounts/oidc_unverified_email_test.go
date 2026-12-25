package accounts

import (
	"context"
	"testing"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/pkg/signing"
)

// TestOIDCSignupNeverStoresAnUnverifiedEmail: with a custom SignupUsername,
// an identity whose email the provider did not verify can still sign up, but
// its email is not stored (and not claimed) as the account's address.
func TestOIDCSignupNeverStoresAnUnverifiedEmail(t *testing.T) {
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
	s, err := New(Options{DB: f.DB, Cost: 10, SocialSignup: true,
		SignupUsername:      func(_ context.Context, id Identity) (string, error) { return "handle-" + id.Subject, nil },
		RegistrationEnabled: true, VerificationSigner: signer,
		DeliverVerification:   func(_ context.Context, _ User, raw string) error { box.links = append(box.links, raw); return nil },
		NotifyExistingAccount: func(_ context.Context, u User) error { box.notices = append(box.notices, u.Username); return nil }})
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
	raw, err := s.LoginIdentity(t.Context(), Identity{Provider: "selfhosted", Subject: "7", Email: "ceo@company.example", EmailVerified: false})
	if err != nil {
		t.Fatal(err)
	}
	u, err := s.Current(t.Context(), raw)
	if err != nil {
		t.Fatal(err)
	}
	if u.Email != "" {
		t.Fatalf("unverified provider email stored as the account email: %q", u.Email)
	}
	// The real owner of the address can still register it.
	if err := s.Register(t.Context(), "ceo@company.example", "owner-password-1"); err != nil {
		t.Fatal(err)
	}
	if len(box.links) != 1 || len(box.notices) != 0 {
		t.Fatalf("owner registration: links %d, notices %v", len(box.links), box.notices)
	}
	// A verified email is stored.
	raw, err = s.LoginIdentity(t.Context(), Identity{Provider: "selfhosted", Subject: "8", Email: "verified@company.example", EmailVerified: true})
	if err != nil {
		t.Fatal(err)
	}
	if u, err = s.Current(t.Context(), raw); err != nil || u.Email != "verified@company.example" {
		t.Fatalf("verified email = %q, %v", u.Email, err)
	}
}

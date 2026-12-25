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

type registrationMailbox struct {
	links   []string
	notices []string
}

func (m *registrationMailbox) last(t *testing.T) string {
	t.Helper()
	if len(m.links) == 0 {
		t.Fatal("no verification link delivered")
	}
	return m.links[len(m.links)-1]
}

func newRegistrationService(t *testing.T) (*Service, *registrationMailbox, *gorm.DB) {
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
	s, err := New(Options{DB: f.DB, Cost: 10, RegistrationEnabled: true, VerificationSigner: signer,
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
	return s, box, f.DB
}

const (
	victim           = "victim@example.com"
	attackerPassword = "attacker-password-1"
	ownerPassword    = "owner-password-1"
)

// requireOnlyOwnerPassword asserts the account is active, signs in with the
// owner's password and never with the attacker's.
func requireOnlyOwnerPassword(t *testing.T, s *Service) {
	t.Helper()
	if _, err := s.Login(t.Context(), victim, ownerPassword); err != nil {
		t.Fatalf("owner cannot sign in: %v", err)
	}
	if _, err := s.Login(t.Context(), victim, attackerPassword); !errors.Is(err, ErrCredentials) {
		t.Fatalf("attacker's registration password signs in: %v", err)
	}
}

// TestRegistrationPreClaimAttackerFirst: an attacker registers the victim's
// address before the victim does.
func TestRegistrationPreClaimAttackerFirst(t *testing.T) {
	s, box, _ := newRegistrationService(t)
	if err := s.Register(t.Context(), victim, attackerPassword); err != nil {
		t.Fatal(err)
	}
	attackerLink := box.last(t) // delivered to the victim's mailbox
	if err := s.Register(t.Context(), victim, ownerPassword); err != nil {
		t.Fatalf("owner registration after a pending claim: %v", err)
	}
	ownerLink := box.last(t)
	if ownerLink == attackerLink {
		t.Fatal("owner's registration delivered no link of its own")
	}
	// Clicking the attacker's link never activates the attacker's password.
	if err := s.VerifyEmail(t.Context(), attackerLink, ownerPassword); !errors.Is(err, ErrCredentials) {
		t.Fatalf("attacker's link verified with the owner's password: %v", err)
	}
	if err := s.VerifyEmail(t.Context(), ownerLink, ownerPassword); err != nil {
		t.Fatal(err)
	}
	requireOnlyOwnerPassword(t, s)
	// The attacker's claim is gone once the owner verified.
	if err := s.VerifyEmail(t.Context(), attackerLink, attackerPassword); !errors.Is(err, ErrCredentials) {
		t.Fatalf("attacker's claim survived verification: %v", err)
	}
	requireOnlyOwnerPassword(t, s)
}

// TestRegistrationPreClaimOwnerFirst: the attacker registers the address after
// the owner, so the owner's mailbox also receives the attacker's link.
func TestRegistrationPreClaimOwnerFirst(t *testing.T) {
	s, box, _ := newRegistrationService(t)
	if err := s.Register(t.Context(), victim, ownerPassword); err != nil {
		t.Fatal(err)
	}
	ownerLink := box.last(t)
	if err := s.Register(t.Context(), victim, attackerPassword); err != nil {
		t.Fatal(err)
	}
	attackerLink := box.last(t)
	if err := s.VerifyEmail(t.Context(), attackerLink, ownerPassword); !errors.Is(err, ErrCredentials) {
		t.Fatalf("attacker's link verified with the owner's password: %v", err)
	}
	if err := s.VerifyEmail(t.Context(), ownerLink, ownerPassword); err != nil {
		t.Fatalf("owner's link no longer works after a later claim: %v", err)
	}
	requireOnlyOwnerPassword(t, s)
}

// TestRegistrationPreClaimResend: the victim never registered and uses resend
// on an address the attacker claimed.
func TestRegistrationPreClaimResend(t *testing.T) {
	s, box, _ := newRegistrationService(t)
	if err := s.Register(t.Context(), victim, attackerPassword); err != nil {
		t.Fatal(err)
	}
	if err := s.ResendVerification(t.Context(), victim); err != nil {
		t.Fatal(err)
	}
	resent := box.last(t)
	if err := s.VerifyEmail(t.Context(), resent, ownerPassword); !errors.Is(err, ErrCredentials) {
		t.Fatalf("resent link activated another registrant's claim: %v", err)
	}
	if _, err := s.Login(t.Context(), victim, attackerPassword); !errors.Is(err, ErrCredentials) {
		t.Fatalf("unverified account signs in: %v", err)
	}
	// The victim registers and verifies their own claim.
	if err := s.Register(t.Context(), victim, ownerPassword); err != nil {
		t.Fatal(err)
	}
	if err := s.VerifyEmail(t.Context(), box.last(t), ownerPassword); err != nil {
		t.Fatal(err)
	}
	requireOnlyOwnerPassword(t, s)
}

// TestRegistrationExpiresAndReleasesAddress: unverified registrations expire
// and Cleanup releases the address so it cannot stay claimed.
func TestRegistrationExpiresAndReleasesAddress(t *testing.T) {
	s, box, db := newRegistrationService(t)
	if err := s.Register(t.Context(), victim, attackerPassword); err != nil {
		t.Fatal(err)
	}
	stale := box.last(t)
	if err := db.Exec("UPDATE accounts_users SET registration_expires=now()-interval '1 minute'").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("UPDATE accounts_verifications SET expires=now()-interval '1 minute'").Error; err != nil {
		t.Fatal(err)
	}
	if err := s.VerifyEmail(t.Context(), stale, attackerPassword); !errors.Is(err, ErrCredentials) {
		t.Fatalf("expired registration verified: %v", err)
	}
	if err := s.Cleanup(t.Context()); err != nil {
		t.Fatal(err)
	}
	var count int64
	db.Raw("SELECT count(*) FROM accounts_users").Scan(&count)
	if count != 0 {
		t.Fatalf("expired registration kept its address: %d users", count)
	}
	if err := s.Register(t.Context(), victim, ownerPassword); err != nil {
		t.Fatal(err)
	}
	if err := s.VerifyEmail(t.Context(), box.last(t), ownerPassword); err != nil {
		t.Fatal(err)
	}
	requireOnlyOwnerPassword(t, s)
	// Cleanup never deletes verified accounts.
	if err := db.Exec("UPDATE accounts_users SET registration_expires=now()-interval '1 minute'").Error; err != nil {
		t.Fatal(err)
	}
	if err := s.Cleanup(t.Context()); err != nil {
		t.Fatal(err)
	}
	requireOnlyOwnerPassword(t, s)
}

// TestRegistrationLeavesAccountsAlone: registering or resending for an address
// that belongs to an account changes nothing and delivers no link; the
// adapters answer both cases identically.
func TestRegistrationLeavesAccountsAlone(t *testing.T) {
	s, box, _ := newRegistrationService(t)
	if _, err := s.CreateUser(t.Context(), UserInput{Username: "victim", Email: victim, Password: ownerPassword}); err != nil {
		t.Fatal(err)
	}
	for _, address := range []string{victim, "VICTIM@example.com", "victim"} {
		if err := s.Register(t.Context(), address, attackerPassword); err != nil && !errors.Is(err, ErrCredentials) {
			t.Fatalf("register %q: %v", address, err)
		}
		if err := s.ResendVerification(t.Context(), address); err != nil {
			t.Fatalf("resend %q: %v", address, err)
		}
	}
	if len(box.links) != 0 {
		t.Fatalf("delivered %d links for an existing account", len(box.links))
	}
	// Each registration attempt notified the account holder instead.
	if len(box.notices) != 2 {
		t.Fatalf("existing-account notices = %v", box.notices)
	}
	if _, err := s.Login(t.Context(), "victim", ownerPassword); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Login(t.Context(), "victim", attackerPassword); !errors.Is(err, ErrCredentials) {
		t.Fatalf("registration changed an existing account's password: %v", err)
	}
}

// TestRegistrationDoesEqualWorkForNewAndExistingAddresses: so that response
// timing does not reveal registered addresses, every registration performs
// exactly one delivery through the host: a verification link for a new or
// pending address, a notice for an address that has an account.
func TestRegistrationDoesEqualWorkForNewAndExistingAddresses(t *testing.T) {
	s, box, _ := newRegistrationService(t)
	if _, err := s.CreateUser(t.Context(), UserInput{Username: "taken@example.com", Email: "taken@example.com", Password: ownerPassword}); err != nil {
		t.Fatal(err)
	}
	deliveries := func() int { return len(box.links) + len(box.notices) }
	for _, address := range []string{"new@example.com", "new@example.com", "taken@example.com"} {
		before := deliveries()
		if err := s.Register(t.Context(), address, ownerPassword); err != nil {
			t.Fatal(err)
		}
		if deliveries() != before+1 {
			t.Fatalf("register %s performed %d deliveries", address, deliveries()-before)
		}
	}
	if len(box.notices) != 1 || box.notices[0] != "taken@example.com" || len(box.links) != 2 {
		t.Fatalf("links %d notices %v", len(box.links), box.notices)
	}
}

func TestRegistrationRequiresExistingAccountNotice(t *testing.T) {
	keys, err := signing.NewKeyring(signing.Keys{Current: signing.GenerateKey()})
	if err != nil {
		t.Fatal(err)
	}
	signer, err := keys.Signer("accounts:verify-email")
	if err != nil {
		t.Fatal(err)
	}
	f := postgres.New(t)
	_, err = New(Options{DB: f.DB, RegistrationEnabled: true, VerificationSigner: signer, DeliverVerification: func(context.Context, User, string) error { return nil }})
	if err == nil {
		t.Fatal("registration enabled without an existing-account notice")
	}
}

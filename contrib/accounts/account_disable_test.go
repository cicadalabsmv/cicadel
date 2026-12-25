package accounts

import (
	"errors"
	"testing"
)

// TestAdministratorDisableWinsOverVerification: an administrator disables a
// registration before it is verified. Neither the outstanding link, resend
// nor registering again can make it active, and Cleanup keeps the disabled
// account so the address stays blocked.
func TestAdministratorDisableWinsOverVerification(t *testing.T) {
	s, box, db := newRegistrationService(t)
	if err := s.Register(t.Context(), victim, ownerPassword); err != nil {
		t.Fatal(err)
	}
	link := box.last(t)
	var id int64
	if err := db.Raw("SELECT id FROM accounts_users WHERE username=?", victim).Scan(&id).Error; err != nil || id == 0 {
		t.Fatal(id, err)
	}
	if err := s.SetActive(t.Context(), id, false); err != nil {
		t.Fatal(err)
	}
	if err := s.VerifyEmail(t.Context(), link, ownerPassword); !errors.Is(err, ErrCredentials) {
		t.Fatalf("disabled registration verified: %v", err)
	}
	delivered := len(box.links)
	if err := s.ResendVerification(t.Context(), victim); err != nil {
		t.Fatal(err)
	}
	if err := s.Register(t.Context(), victim, ownerPassword); err != nil {
		t.Fatal(err)
	}
	if len(box.links) != delivered {
		t.Fatal("a disabled registration received a new verification link")
	}
	if err := s.Cleanup(t.Context()); err != nil {
		t.Fatal(err)
	}
	var active, exists bool
	if err := db.Raw("SELECT true, active FROM accounts_users WHERE id=?", id).Row().Scan(&exists, &active); err != nil || !exists || active {
		t.Fatalf("disabled registration: exists=%v active=%v err=%v", exists, active, err)
	}
	if _, err := s.Login(t.Context(), victim, ownerPassword); !errors.Is(err, ErrCredentials) {
		t.Fatalf("disabled registration signs in: %v", err)
	}
}

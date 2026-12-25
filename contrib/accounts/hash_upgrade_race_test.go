package accounts

import (
	"testing"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/management"
)

// racingHasher verifies like its legacy hasher, and the first time it is armed
// it lets a concurrent login win the upgrade: it stores the preferred hash of
// the same password before the caller's compare-and-swap runs.
type racingHasher struct {
	PasswordHasher
	race func()
}

func (h *racingHasher) Verify(encoded, password string) bool {
	ok := h.PasswordHasher.Verify(encoded, password)
	if ok && h.race != nil {
		race := h.race
		h.race = nil
		race()
	}
	return ok
}

// TestConcurrentHashUpgradeKeepsCorrectLogin: two logins with the right
// password both verify a legacy hash; the one that loses the upgrade
// compare-and-swap must still sign in.
func TestConcurrentHashUpgradeKeepsCorrectLogin(t *testing.T) {
	f := postgres.New(t)
	legacy, err := BcryptHasher(10)
	if err != nil {
		t.Fatal(err)
	}
	preferred, err := Argon2idHasher(0, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	old, err := New(Options{DB: f.DB, Hashers: []PasswordHasher{legacy}, PreferredHasher: "bcrypt"})
	if err != nil {
		t.Fatal(err)
	}
	app, err := cicadel.New(apptest.Settings(), []cicadel.App{old.App()})
	if err != nil {
		t.Fatal(err)
	}
	if err = (management.Manager{App: app, DB: f.DB}).Run(t.Context(), []string{"migrate"}); err != nil {
		t.Fatal(err)
	}
	u, err := old.Create(t.Context(), "owner", "owner-password-1")
	if err != nil {
		t.Fatal(err)
	}
	racing := &racingHasher{PasswordHasher: legacy}
	s, err := New(Options{DB: f.DB, Hashers: []PasswordHasher{preferred, racing}, PreferredHasher: "argon2id"})
	if err != nil {
		t.Fatal(err)
	}
	racing.race = func() {
		winner, err := preferred.Hash("owner-password-1")
		if err != nil {
			t.Fatal(err)
		}
		if err := f.DB.Exec("UPDATE accounts_users SET password_hash=? WHERE id=?", winner, u.ID).Error; err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.Authenticate(t.Context(), "owner", "owner-password-1")
	if err != nil || got.ID != u.ID {
		t.Fatalf("login that lost the upgrade race = %+v, %v", got.ID, err)
	}
	if racing.race != nil {
		t.Fatal("the concurrent upgrade was not simulated")
	}
	var stored string
	f.DB.Raw("SELECT password_hash FROM accounts_users WHERE id=?", u.ID).Scan(&stored)
	if !preferred.Recognizes(stored) || !preferred.Verify(stored, "owner-password-1") {
		t.Fatal("the winning upgrade was overwritten or lost")
	}
}

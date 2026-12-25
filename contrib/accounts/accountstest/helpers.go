package accountstest

import (
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/contrib/accounts"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"gorm.io/gorm"
)

// NewService constructs a test *accounts.Service backed by db using the fast
// test-only Argon2id profile and starter account defaults
// (PreferredHasher: "argon2id", CaseInsensitiveUsernames: true,
// StandardPasswordValidators: true) matching project.Build.
//
// It activates security.EnableFastTestPasswordHashing for the lifetime of t
// (strictly test-only; production defaults are never weakened) and fails the
// test on construction error. Optional opts[0] overrides the defaults (DB
// defaults to db and PreferredHasher defaults to "argon2id" when omitted and
// Hashers is empty).
func NewService(t testing.TB, db *gorm.DB, opts ...accounts.Options) *accounts.Service {
	t.Helper()
	if db == nil {
		t.Fatal("accountstest: NewService requires a PostgreSQL *gorm.DB")
	}
	if testing.Testing() {
		t.Cleanup(security.EnableFastTestPasswordHashing())
	}
	cfg := accounts.Options{
		DB:                         db,
		PreferredHasher:            "argon2id",
		CaseInsensitiveUsernames:   true,
		StandardPasswordValidators: true,
	}
	if len(opts) > 0 {
		cfg = opts[0]
		if cfg.DB == nil {
			cfg.DB = db
		}
		if cfg.PreferredHasher == "" && len(cfg.Hashers) == 0 {
			cfg.PreferredHasher = "argon2id"
		}
	}
	svc, err := accounts.New(cfg)
	if err != nil {
		t.Fatalf("accountstest: NewService: %v", err)
	}
	return svc
}

// CreateAndLogin creates a user via service, grants any specified permissions
// (with cleanup revocation via Grant), and signs the browser client in via
// CookieLogin.
func CreateAndLogin(t testing.TB, client *apptest.Client, service *accounts.Service, username, password string, perms ...string) accounts.User {
	t.Helper()
	return createAndLogin(t, client, service, accounts.UserInput{
		Username: username,
		Email:    emailIfAddress(username),
		Password: password,
	}, perms...)
}

// LoginStaff creates a staff user via service, grants any specified permissions
// (with cleanup revocation via Grant), and signs the browser client in via
// CookieLogin.
func LoginStaff(t testing.TB, client *apptest.Client, service *accounts.Service, username, password string, perms ...string) accounts.User {
	t.Helper()
	return createAndLogin(t, client, service, accounts.UserInput{
		Username: username,
		Email:    emailIfAddress(username),
		Password: password,
		Staff:    true,
	}, perms...)
}

// LoginSuperuser creates a superuser (and staff) account via service and signs
// the browser client in via CookieLogin.
func LoginSuperuser(t testing.TB, client *apptest.Client, service *accounts.Service, username, password string) accounts.User {
	t.Helper()
	return createAndLogin(t, client, service, accounts.UserInput{
		Username:  username,
		Email:     emailIfAddress(username),
		Password:  password,
		Staff:     true,
		Superuser: true,
	})
}

func createAndLogin(t testing.TB, client *apptest.Client, service *accounts.Service, input accounts.UserInput, perms ...string) accounts.User {
	t.Helper()
	if client == nil {
		t.Fatal("accountstest: client is required")
	}
	if service == nil {
		t.Fatal("accountstest: accounts service is required")
	}
	user, err := service.CreateUser(t.Context(), input)
	if err != nil {
		t.Fatalf("accountstest: create user %q: %v", input.Username, err)
	}
	if len(perms) > 0 {
		Grant(t, service, user.ID, perms...)
	}
	CookieLogin(t, client, input.Username, input.Password)
	return user
}

func emailIfAddress(username string) string {
	if strings.Contains(username, "@") {
		return username
	}
	return ""
}

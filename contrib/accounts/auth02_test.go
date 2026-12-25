package accounts

import (
	"context"
	"crypto/subtle"
	"errors"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/pkg/security"
)

type importedHasher struct{}

func (importedHasher) Name() string                  { return "imported" }
func (importedHasher) Recognizes(hash string) bool   { return strings.HasPrefix(hash, "imported$") }
func (importedHasher) Hash(p string) (string, error) { return "imported$" + p, nil }
func (importedHasher) Verify(hash, p string) bool {
	return subtle.ConstantTimeCompare([]byte(hash), []byte("imported$"+p)) == 1
}
func (importedHasher) NeedsRehash(string) bool { return true }

type countingHasher struct {
	PasswordHasher
	calls *int
}

func (h countingHasher) Verify(hash, p string) bool {
	*h.calls++
	return h.PasswordHasher.Verify(hash, p)
}

func TestAUTH02UnknownUserWork(t *testing.T) {
	bcryptCount, argonCount := 0, 0
	b := countingHasher{bcryptHasher{10}, &bcryptCount}
	a := countingHasher{argonHasher{19456, 2, 1}, &argonCount}
	bh, _ := b.Hash("valid-secret-123")
	ah, _ := a.Hash("valid-secret-123")
	s := &Service{options: Options{Hashers: []PasswordHasher{a, b}}, dummyHashes: []string{ah, bh}, passwordSlots: make(chan struct{}, 1)}
	if _, err := s.verify(t.Context(), "", "bad-secret-123"); !errors.Is(err, ErrCredentials) {
		t.Fatal(err)
	}
	if bcryptCount != 1 || argonCount != 1 {
		t.Fatal("unknown user skipped a hasher", bcryptCount, argonCount)
	}
	if _, err := s.verify(t.Context(), bh, "bad-secret-123"); !errors.Is(err, ErrCredentials) || bcryptCount != 2 || argonCount != 2 {
		t.Fatal("known user did different work", bcryptCount, argonCount)
	}
}

func TestAUTH02HashUpgradeAndImport(t *testing.T) {
	f := postgres.New(t)
	if e := f.DB.Exec(schemaSQL(t)).Error; e != nil {
		t.Fatal(e)
	}
	old, e := New(Options{DB: f.DB, Cost: 10})
	if e != nil {
		t.Fatal(e)
	}
	u, e := old.Create(t.Context(), "ada", "a strong secret 123")
	if e != nil {
		t.Fatal(e)
	}
	if !strings.HasPrefix(u.PasswordHash, "$2") {
		t.Fatal("legacy bcrypt not stored")
	}
	modern, e := New(Options{DB: f.DB, PreferredHasher: "argon2id", Cost: 10})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = modern.Authenticate(t.Context(), "ada", "a strong secret 123"); e != nil {
		t.Fatal(e)
	}
	f.DB.First(&u, u.ID)
	if !strings.HasPrefix(u.PasswordHash, "$argon2id$v=19$m=19456,t=2,p=1$") {
		t.Fatal("not upgraded", u.PasswordHash)
	}
	if _, e = modern.Authenticate(t.Context(), "ada", "wrong secret 123"); !errors.Is(e, ErrCredentials) {
		t.Fatal(e)
	}
	oldHash := u.PasswordHash
	stronger, e := New(Options{DB: f.DB, PreferredHasher: "argon2id", ArgonMemory: 24576, Cost: 10})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = stronger.Authenticate(t.Context(), "ada", "a strong secret 123"); e != nil {
		t.Fatal(e)
	}
	f.DB.First(&u, u.ID)
	if u.PasswordHash == oldHash || !strings.Contains(u.PasswordHash, "m=24576") {
		t.Fatal("cost not upgraded")
	}
	custom, e := New(Options{DB: f.DB, PreferredHasher: "argon2id", Hashers: []PasswordHasher{argonHasher{19456, 2, 1}, importedHasher{}}, Cost: 10})
	if e != nil {
		t.Fatal(e)
	}
	if e = f.DB.Model(&User{}).Where("id=?", u.ID).Update("password_hash", "imported$a strong secret 123").Error; e != nil {
		t.Fatal(e)
	}
	if _, e = custom.Authenticate(t.Context(), "ada", "a strong secret 123"); e != nil {
		t.Fatal(e)
	}
	f.DB.First(&u, u.ID)
	if !strings.HasPrefix(u.PasswordHash, "$argon2id$") {
		t.Fatal("import not upgraded")
	}
	if _, e = custom.Authenticate(t.Context(), "unknown", "a strong secret 123"); !errors.Is(e, ErrCredentials) {
		t.Fatal(e)
	}
}

func TestAUTH02ValidationAndBounds(t *testing.T) {
	s := &Service{passwordSlots: make(chan struct{}, 1), options: Options{Cost: 10, PreferredHasher: "argon2id", PasswordValidators: []PasswordValidator{func(context.Context, string, User) []string { return []string{"Custom rule failed."} }}}}
	e := s.validatePassword(t.Context(), "123456789012", User{Username: "123456789012"})
	var failures PasswordErrors
	if !errors.As(e, &failures) || len(failures) < 3 {
		t.Fatal(e)
	}
	for _, msg := range []string{"similar", "numeric", "Custom"} {
		if !strings.Contains(e.Error(), msg) {
			t.Fatal("missing", msg, e)
		}
	}
	if e = s.validatePassword(t.Context(), "password123456", User{}); e == nil || !strings.Contains(e.Error(), "common") {
		t.Fatal("common password accepted", e)
	}
	if e = s.validatePassword(t.Context(), strings.Repeat("a", MaxPasswordBytes+1), User{}); e == nil {
		t.Fatal("overlong password accepted")
	}
	s.options.PasswordValidators = nil
	if _, e = s.hash(t.Context(), strings.Repeat("long ", 30)); e != nil {
		t.Fatal("Argon2id rejected a password above bcrypt's limit", e)
	}
	s.options.DisableCommonPasswords = true
	if e = s.validatePassword(t.Context(), "password123456", User{}); e != nil {
		t.Fatal("common-password validator could not be disabled", e)
	}
	legacy := bcryptHasher{10}
	if _, e = legacy.Hash(strings.Repeat("x", 73)); e == nil {
		t.Fatal("bcrypt truncation")
	}
	if legacy.Verify("$2a$17$aaaaaaaaaaaaaaaaaaaaaaAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", "test") {
		t.Fatal("over-cost bcrypt accepted")
	}
	if _, _, _, _, _, ok := parseArgon("$argon2id$v=19$m=999999,t=2,p=1$YWJjZGVmZ2hpamtsbW5vcA$YWJj"); ok {
		t.Fatal("over-cost argon accepted")
	}
}

func TestAUTH02ValidationOnPasswordTransitions(t *testing.T) {
	f := postgres.New(t)
	if e := f.DB.Exec(schemaSQL(t)).Error; e != nil {
		t.Fatal(e)
	}
	var recovery string
	s, e := New(Options{DB: f.DB, PreferredHasher: "argon2id", DeliverRecovery: func(_ context.Context, _ User, raw string) error { recovery = raw; return nil }})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.CreateUser(t.Context(), UserInput{Username: "ada@example.com", Email: "ada@example.com", Password: "ada@example.com"}); e == nil {
		t.Fatal("similar password accepted on create")
	}
	u, e := s.Create(t.Context(), "ada@example.com", "a strong secret 123")
	if e != nil {
		t.Fatal(e)
	}
	raw, e := s.Login(t.Context(), u.Username, "a strong secret 123")
	if e != nil {
		t.Fatal(e)
	}
	if e = s.ChangePassword(t.Context(), u.ID, "a strong secret 123", "password123456"); e == nil {
		t.Fatal("common password accepted on change")
	}
	if _, e = s.Current(t.Context(), raw); e != nil {
		t.Fatal("failed change revoked session", e)
	}
	if e = s.RequestRecovery(t.Context(), u.Username); e != nil {
		t.Fatal(e)
	}
	if e = s.ResetPassword(t.Context(), recovery, "123456789012"); e == nil {
		t.Fatal("numeric password accepted on reset")
	}
	if e = s.ResetPassword(t.Context(), recovery, "a different secret 456"); e != nil {
		t.Fatal("failed reset consumed token", e)
	}
	if _, e = s.Current(t.Context(), raw); !errors.Is(e, ErrCredentials) {
		t.Fatal("reset did not revoke session", e)
	}
	if _, e = s.Authenticate(t.Context(), u.Username, "a different secret 456"); e != nil {
		t.Fatal(e)
	}
}

func TestFastTestArgon2idIsolatedToStartProject(t *testing.T) {
	// 1. Outside StartProject, production Argon2id defaults (19456 KiB, 2 iter, 1 lane) are untouched.
	if security.UseFastTestPasswordHashing() {
		t.Fatal("fast test password hashing must be disabled by default")
	}
	prodHasher, err := Argon2idHasher(0, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	prodHash, err := prodHasher.Hash("a strong secret 123")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(prodHash, "$argon2id$v=19$m=19456,t=2,p=1$") {
		t.Fatalf("production Argon2idHasher default hash = %q, want m=19456,t=2,p=1", prodHash)
	}

	fProd := postgres.New(t)
	if err := fProd.DB.Exec(schemaSQL(t)).Error; err != nil {
		t.Fatal(err)
	}
	prodSvc, err := New(Options{DB: fProd.DB, PreferredHasher: "argon2id", Cost: 12})
	if err != nil {
		t.Fatal(err)
	}
	prodUser, err := prodSvc.Create(t.Context(), "prod-default@example.com", "a strong secret 123")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(prodUser.PasswordHash, "$argon2id$v=19$m=19456,t=2,p=1$") {
		t.Fatalf("production accounts.New default hash = %q, want m=19456,t=2,p=1", prodUser.PasswordHash)
	}
	prodBcryptSvc, err := New(Options{DB: fProd.DB})
	if err != nil {
		t.Fatal(err)
	}
	prodBcryptUser, err := prodBcryptSvc.Create(t.Context(), "prod-bcrypt@example.com", "a strong secret 123")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(prodBcryptUser.PasswordHash, "$2a$12$") {
		t.Fatalf("production accounts.New default bcrypt hash = %q, want cost 12 ($2a$12$)", prodBcryptUser.PasswordHash)
	}

	// 2. Inside apptest.StartProject, fast test password hashing is active for both
	// project-configured Argon2id services (including their dummy bcrypt verifier)
	// and default accounts.New(Options{DB: ...}) callers.
	var fastHash string
	t.Run("startproject", func(t *testing.T) {
		var svc *Service
		h := apptest.StartProject(t, func(ctx context.Context, _ ...string) (management.Manager, func(), error) {
			s := apptest.Settings()
			s.DatabaseURL = fProd.URL
			app, err := cicadel.New(s, []cicadel.App{Descriptor()})
			if err != nil {
				return management.Manager{}, nil, err
			}
			svc, err = New(Options{DB: fProd.DB, PreferredHasher: "argon2id", Cost: 12})
			if err != nil {
				return management.Manager{}, nil, err
			}
			return management.Manager{App: app, DB: fProd.DB}, func() {}, nil
		}, apptest.ProjectOptions{SkipMigrate: true})
		_ = h

		if !security.UseFastTestPasswordHashing() {
			t.Fatal("fast test password hashing should be active inside StartProject")
		}
		if len(svc.dummyHashes) < 2 || !strings.HasPrefix(svc.dummyHashes[1], "$2a$04$") {
			t.Fatalf("StartProject secondary bcrypt dummy hash = %v, want fast bcrypt cost 4 ($2a$04$)", svc.dummyHashes)
		}
		u, err := svc.Create(t.Context(), "fast-test@example.com", "a strong secret 123")
		if err != nil {
			t.Fatal(err)
		}
		fastHash = u.PasswordHash
		if !strings.HasPrefix(fastHash, "$argon2id$v=19$m=64,t=1,p=1$") {
			t.Fatalf("StartProject fast Argon2id hash = %q, want m=64,t=1,p=1", fastHash)
		}
		if _, err := svc.Login(t.Context(), "fast-test@example.com", "a strong secret 123"); err != nil {
			t.Fatalf("StartProject login failed with fast Argon2id profile: %v", err)
		}

		// Bare accounts.New(Options{DB: ...}) inside StartProject also uses fast hashing
		// and authenticates cleanly against project.Build's Argon2id service.
		bareSvc, err := New(Options{DB: fProd.DB})
		if err != nil {
			t.Fatal(err)
		}
		bareUser, err := bareSvc.Create(t.Context(), "bare-fast@example.com", "a strong secret 123")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(bareUser.PasswordHash, "$2a$04$") {
			t.Fatalf("StartProject bare accounts.New hash = %q, want fast bcrypt cost 4 ($2a$04$)", bareUser.PasswordHash)
		}
		if _, err := svc.Login(t.Context(), "bare-fast@example.com", "a strong secret 123"); err != nil {
			t.Fatalf("StartProject login for bare-seeded user failed: %v", err)
		}
	})

	// 3. After StartProject exits, production parseArgon rejects low-memory test hashes.
	if security.UseFastTestPasswordHashing() {
		t.Fatal("fast test password hashing must be disabled after StartProject cleanup")
	}
	if _, _, _, _, _, ok := parseArgon(fastHash); ok {
		t.Fatalf("production parseArgon accepted fast test hash %q", fastHash)
	}
	if prodHasher.Verify(fastHash, "a strong secret 123") {
		t.Fatal("production Argon2idHasher accepted fast test hash")
	}
}

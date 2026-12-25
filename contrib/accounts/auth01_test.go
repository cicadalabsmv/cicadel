package accounts

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"gorm.io/gorm"
)

func TestAUTH01UserMetadataAndBackends(t *testing.T) {
	f := postgres.New(t)
	if err := f.DB.Exec(schemaSQL(t)).Error; err != nil {
		t.Fatal(err)
	}
	// Case-insensitive identifiers are the generated-project opt-in; the
	// released exact semantics are covered by username_compat_test.go.
	s, err := New(Options{DB: f.DB, Cost: 10, CaseInsensitiveUsernames: true})
	if err != nil {
		t.Fatal(err)
	}
	u, err := s.CreateUser(t.Context(), UserInput{Username: " Ada ", Email: "ADA@example.com", FirstName: "Ada", LastName: "Lovelace", Password: "strong-password", Superuser: true})
	if err != nil || !u.Staff || !u.Superuser || u.DateJoined.IsZero() || u.Username != "ada" || u.Email != "ada@example.com" {
		t.Fatal(u, err)
	}
	if _, err = s.Create(t.Context(), "ada", "strong-password"); err == nil {
		t.Fatal("case-folded username duplicate accepted")
	}
	if _, err = s.CreateUser(t.Context(), UserInput{Username: "other", Email: "ada@EXAMPLE.com", Password: "strong-password"}); err == nil {
		t.Fatal("case-folded email duplicate accepted")
	}
	if got, err := s.Authenticate(t.Context(), " aDA ", "strong-password"); err != nil || got.ID != u.ID || got.AuthBackend != "password" {
		t.Fatal(got, err)
	}
	var order []string
	custom, err := New(Options{DB: f.DB, Cost: 10, Backends: []NamedBackend{
		{Name: "first", Authenticate: func(context.Context, string, string) (int64, error) {
			order = append(order, "first")
			return 0, ErrCredentials
		}},
		{Name: "second", Authenticate: func(context.Context, string, string) (int64, error) {
			order = append(order, "second")
			return u.ID, nil
		}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	got, err := custom.Authenticate(t.Context(), "ignored", "ignored")
	if err != nil || got.AuthBackend != "second" || strings.Join(order, ",") != "first,second" {
		t.Fatal(got, order, err)
	}
	raw, err := custom.Login(t.Context(), "ignored", "ignored")
	if err != nil {
		t.Fatal(err)
	}
	if current, err := custom.Current(t.Context(), raw); err != nil || current.AuthBackend != "second" {
		t.Fatal("current-user backend", current.AuthBackend, err)
	}
	var backend string
	if err = f.DB.Raw("SELECT backend FROM accounts_sessions WHERE token=?", digest(raw)).Scan(&backend).Error; err != nil || backend != "second" {
		t.Fatal(backend, err)
	}
	var lastLogin *string
	if err = f.DB.Raw("SELECT last_login::text FROM accounts_users WHERE id=?", u.ID).Scan(&lastLogin).Error; err != nil || lastLogin == nil {
		t.Fatal(lastLogin, err)
	}
	if err = s.SetActive(t.Context(), u.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err = custom.Authenticate(t.Context(), "ignored", "ignored"); !errors.Is(err, ErrCredentials) {
		t.Fatal(err)
	}
	if err = s.SetActive(t.Context(), u.ID, true); err != nil {
		t.Fatal(err)
	}
	var methods []string
	unified, err := New(Options{DB: f.DB, Cost: 10, AuthenticationMethods: []AuthenticationMethod{
		{Name: "first", Authenticate: func(_ context.Context, tx *gorm.DB, _ Credentials) (User, error) {
			methods = append(methods, "first")
			if err := tx.Model(&User{}).Where("id=?", u.ID).Update("first_name", "Wrong").Error; err != nil {
				return User{}, err
			}
			return User{}, ErrCredentials
		}},
		{Name: "second", Authenticate: func(context.Context, *gorm.DB, Credentials) (User, error) {
			methods = append(methods, "second")
			return u, nil
		}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := unified.AuthenticateCredentials(t.Context(), Credentials{Username: "ignored"}); err != nil || got.AuthBackend != "second" || strings.Join(methods, ",") != "first,second" {
		t.Fatal(got, methods, err)
	}
	var firstName string
	if err := f.DB.Raw("SELECT first_name FROM accounts_users WHERE id=?", u.ID).Scan(&firstName).Error; err != nil || firstName != "Ada" {
		t.Fatal("rejected backend committed writes", firstName, err)
	}
}

func TestAUTH01UnifiedIdentityAuthentication(t *testing.T) {
	refuse := false
	s, ctx, _, _ := identityHost(t, Options{SocialSignup: true}, &refuse)
	configured, err := s.WithAuthenticationMethods(AuthenticationMethod{Name: "other", Authenticate: func(context.Context, *gorm.DB, Credentials) (User, error) { return User{}, ErrCredentials }}, s.PasswordMethod(), s.OIDCMethod())
	if err != nil {
		t.Fatal(err)
	}
	id := ada()
	u, err := configured.AuthenticateCredentials(ctx, Credentials{Identity: &id})
	if err != nil || u.AuthBackend != "oidc:google" || !u.IsAuthenticated() {
		t.Fatal(u, err)
	}
	raw, err := configured.LoginIdentity(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	current, err := configured.Current(ctx, raw)
	if err != nil || current.ID != u.ID || current.AuthBackend != "oidc:google" || current.LastLogin == nil {
		t.Fatal(current, err)
	}
}

func TestAUTH01CurrentUserAndPredicate(t *testing.T) {
	if CurrentUser(context.Background()).IsAuthenticated() {
		t.Fatal("anonymous user authenticated")
	}
	u := User{ID: 1, Active: true, Staff: false}
	ctx := context.WithValue(context.Background(), userKey{}, u)
	if !CurrentUser(ctx).IsAuthenticated() {
		t.Fatal("current user missing")
	}
	b := &Browser{}
	guard := b.UserPassesTest("/accounts/login", func(u User) bool { return u.Staff })
	hit := false
	h := guard(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit = true }))
	r := httptest.NewRequest(http.MethodGet, "/private?tab=1", nil).WithContext(ctx)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if hit || w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/accounts/login?next=%2Fprivate%3Ftab%3D1" {
		t.Fatal(hit, w.Code, w.Header())
	}
	u.Staff = true
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r.WithContext(context.WithValue(ctx, userKey{}, u)))
	if !hit {
		t.Fatal("staff user rejected")
	}
}

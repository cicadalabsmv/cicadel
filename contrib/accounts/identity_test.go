package accounts

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/events"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"gorm.io/gorm"
)

// identityHost migrates the accounts app plus a profiles table on real
// PostgreSQL and returns an application context in which a subscriber
// creates profiles from IdentityLinked.
func identityHost(t *testing.T, o Options, fail *bool) (*Service, context.Context, *gorm.DB, *journal) {
	t.Helper()
	fixture := postgres.New(t)
	o.DB, o.Cost = fixture.DB, 10
	s, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.DB.Exec("CREATE TABLE profiles (user_id bigint PRIMARY KEY, display_name text NOT NULL, picture text NOT NULL)").Error; err != nil {
		t.Fatal(err)
	}
	seen := &journal{}
	profiles := cicadel.App{Name: "profiles", DependsOn: []string{"accounts"}, Subscriptions: []events.Subscription{
		UserCreated.Handle(func(_ context.Context, e UserCreation) error { seen.add("created:" + e.User.Username); return nil }),
		IdentityLinked.Handle(func(_ context.Context, e IdentityLink) error {
			seen.add("linked:" + e.Identity.Provider)
			if fail != nil && *fail {
				return errors.New("profile refused")
			}
			return e.Tx.Exec("INSERT INTO profiles VALUES (?,?,?) ON CONFLICT (user_id) DO UPDATE SET display_name=excluded.display_name", e.UserID, e.Identity.Name, e.Identity.Picture).Error
		}),
		LoggedIn.Handle(func(_ context.Context, e Login) error { seen.add("login:" + e.User.Username); return nil }),
		LoginFailed.Handle(func(_ context.Context, e LoginFailure) error {
			seen.add("failed:" + e.Provider + ":" + e.Username)
			return nil
		}),
	}}
	app, err := cicadel.New(apptest.Settings(), []cicadel.App{s.App(), profiles})
	if err != nil {
		t.Fatal(err)
	}
	if err := (management.Manager{App: app, DB: fixture.DB}).Run(t.Context(), []string{"migrate"}); err != nil {
		t.Fatal(err)
	}
	return s, app.Context(t.Context()), fixture.DB, seen
}

func ada() Identity {
	return Identity{Provider: "google", Subject: "1001", Email: "Ada@Example.com", EmailVerified: true, Name: "Ada Lovelace", Picture: "https://example.com/ada.png", Claims: map[string]any{"hd": "example.com"}}
}

func TestLoginIdentitySignupCreatesUserAndProfile(t *testing.T) {
	refuse := false
	s, ctx, db, seen := identityHost(t, Options{SocialSignup: true}, &refuse)

	raw, err := s.LoginIdentity(ctx, ada())
	if err != nil {
		t.Fatal(err)
	}
	u, err := s.Current(ctx, raw)
	if err != nil || u.Username != "ada@example.com" || u.HasUsablePassword() || u.LastLogin == nil || u.AuthBackend != "oidc:google" {
		t.Fatalf("new user %+v %v", u, err)
	}
	if got := seen.list(); got != "created:ada@example.com,linked:google,login:ada@example.com" {
		t.Fatal(got)
	}
	var name string
	db.Raw("SELECT display_name FROM profiles WHERE user_id=?", u.ID).Scan(&name)
	if name != "Ada Lovelace" {
		t.Fatal("profile not created in the sign-in transaction:", name)
	}
	// An identity-only account has no password to guess.
	if _, err := s.Authenticate(ctx, u.Username, ""); !errors.Is(err, ErrCredentials) {
		t.Fatal(err)
	}
	if _, err := s.Login(ctx, u.Username, u.PasswordHash); !errors.Is(err, ErrCredentials) {
		t.Fatal("unusable hash accepted as a password", err)
	}

	// The second sign-in finds the link by subject, even when the email
	// changed, and refreshes the stored claims.
	changed := ada()
	changed.Email, changed.Claims = "ada@new.example", map[string]any{"hd": "new.example"}
	if _, err := s.LoginIdentity(ctx, changed); err != nil {
		t.Fatal(err)
	}
	var users int64
	db.Raw("SELECT count(*) FROM accounts_users").Scan(&users)
	var email, hd string
	db.Raw("SELECT email, claims->>'hd' FROM accounts_identities WHERE subject='1001'").Row().Scan(&email, &hd)
	if users != 1 || email != "ada@new.example" || hd != "new.example" {
		t.Fatal("second sign-in", users, email, hd)
	}
	linked, err := s.Identities(ctx, u.ID)
	if err != nil || len(linked) != 1 || linked[0].LastLogin == nil {
		t.Fatal(linked, err)
	}

	// A disabled user cannot sign in with an identity.
	if err := s.SetActive(ctx, u.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.LoginIdentity(ctx, ada()); !errors.Is(err, ErrCredentials) {
		t.Fatal("disabled identity sign-in", err)
	}

	// A refusing IdentityLinked handler rolls the whole signup back.
	refuse = true
	grace := Identity{Provider: "google", Subject: "1002", Email: "grace@example.com", EmailVerified: true}
	if _, err := s.LoginIdentity(ctx, grace); err == nil {
		t.Fatal("refused profile still signed in")
	}
	db.Raw("SELECT count(*) FROM accounts_users WHERE username='grace@example.com'").Scan(&users)
	if users != 0 {
		t.Fatal("rolled-back signup left a user")
	}
	refuse = false

	// Unverified emails never name an account.
	if _, err := s.LoginIdentity(ctx, Identity{Provider: "google", Subject: "1003", Email: "eve@example.com"}); !errors.Is(err, ErrIdentityNotLinked) {
		t.Fatal(err)
	}
}

func TestLoginIdentityLinkingPolicy(t *testing.T) {
	s, ctx, _, seen := identityHost(t, Options{}, nil)
	existing, err := s.Create(ctx, "ada@example.com", "initial-password")
	if err != nil {
		t.Fatal(err)
	}
	// Neither signup nor email linking: only linked identities sign in.
	if _, err := s.LoginIdentity(ctx, ada()); !errors.Is(err, ErrIdentityNotLinked) {
		t.Fatal(err)
	}
	if got := seen.list(); got != "created:ada@example.com,failed:google:Ada@Example.com" {
		t.Fatal(got)
	}
	// A signed-in user connects the identity explicitly.
	if err := s.LinkIdentity(ctx, existing.ID, ada()); err != nil {
		t.Fatal(err)
	}
	if err := s.LinkIdentity(ctx, existing.ID, ada()); err != nil {
		t.Fatal("relinking the same identity", err)
	}
	raw, err := s.LoginIdentity(ctx, ada())
	if err != nil {
		t.Fatal(err)
	}
	if u, _ := s.Current(ctx, raw); u.ID != existing.ID {
		t.Fatal("linked identity signed in as", u)
	}
	other, err := s.Create(ctx, "grace@example.com", "initial-password")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.LinkIdentity(ctx, other.ID, ada()); !errors.Is(err, ErrIdentityConflict) {
		t.Fatal("identity moved to another user", err)
	}
	// A user with a password may remove the identity; then it is unlinked.
	if err := s.UnlinkIdentity(ctx, existing.ID, "google", "1001"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.LoginIdentity(ctx, ada()); !errors.Is(err, ErrIdentityNotLinked) {
		t.Fatal(err)
	}

	// LinkVerifiedEmail matches the username case-insensitively, only for
	// verified email.
	s.options.LinkVerifiedEmail = true
	unverified := ada()
	unverified.EmailVerified = false
	if _, err := s.LoginIdentity(ctx, unverified); !errors.Is(err, ErrIdentityNotLinked) {
		t.Fatal("unverified email linked", err)
	}
	raw, err = s.LoginIdentity(ctx, ada())
	if err != nil {
		t.Fatal(err)
	}
	if u, _ := s.Current(ctx, raw); u.ID != existing.ID {
		t.Fatal("email link signed in as", u)
	}

	// SocialSignup with a taken username is a conflict, not a takeover.
	s.options.LinkVerifiedEmail, s.options.SocialSignup = false, true
	if _, err := s.LoginIdentity(ctx, Identity{Provider: "google", Subject: "2002", Email: "grace@example.com", EmailVerified: true}); !errors.Is(err, ErrIdentityConflict) {
		t.Fatal(err)
	}
}

func TestUnlinkKeepsOneSignInMethod(t *testing.T) {
	s, ctx, _, _ := identityHost(t, Options{SocialSignup: true}, nil)
	raw, err := s.LoginIdentity(ctx, ada())
	if err != nil {
		t.Fatal(err)
	}
	u, _ := s.Current(ctx, raw)
	if err := s.UnlinkIdentity(ctx, u.ID, "google", "1001"); !errors.Is(err, ErrLastCredential) {
		t.Fatal(err)
	}
	second := Identity{Provider: "work", Subject: "x-1", Email: "ada@example.com", EmailVerified: true}
	if err := s.LinkIdentity(ctx, u.ID, second); err != nil {
		t.Fatal(err)
	}
	if err := s.UnlinkIdentity(ctx, u.ID, "google", "1001"); err != nil {
		t.Fatal(err)
	}
	if err := s.UnlinkIdentity(ctx, u.ID, "work", "x-1"); !errors.Is(err, ErrLastCredential) {
		t.Fatal(err)
	}
	// Resetting the password gives the account a usable one.
	var token string
	s.options.DeliverRecovery = func(_ context.Context, _ User, raw string) error { token = raw; return nil }
	if err := s.RequestRecovery(ctx, u.Username); err != nil {
		t.Fatal(err)
	}
	if err := s.ResetPassword(ctx, token, "a-new-password"); err != nil {
		t.Fatal(err)
	}
	if err := s.UnlinkIdentity(ctx, u.ID, "work", "x-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Login(ctx, u.Username, "a-new-password"); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentFirstSignInCreatesOneUser(t *testing.T) {
	s, ctx, db, _ := identityHost(t, Options{SocialSignup: true}, nil)
	const rounds, racers = 20, 8
	for round := range rounds {
		id := Identity{Provider: "google", Subject: fmt.Sprint("race-", round), Email: fmt.Sprintf("racer%d@example.com", round), EmailVerified: true}
		var wg sync.WaitGroup
		start := make(chan struct{})
		errs := make(chan error, racers)
		for range racers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				_, err := s.LoginIdentity(ctx, id)
				errs <- err
			}()
		}
		close(start)
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatal("round", round, err)
			}
		}
	}
	var users, identities, sessions int64
	db.Raw("SELECT count(*) FROM accounts_users").Scan(&users)
	db.Raw("SELECT count(*) FROM accounts_identities").Scan(&identities)
	db.Raw("SELECT count(*) FROM accounts_sessions").Scan(&sessions)
	if users != rounds || identities != rounds || sessions != rounds*racers {
		t.Fatal(users, identities, sessions)
	}
}

// TestFirstSignInWaitsForRacingSignup reproduces the interleaving that CI
// hit: the second sign-in reads the identity before the first commits, and
// would check the username after it. The advisory lock makes it wait and see
// the committed link instead of reporting a false conflict.
func TestFirstSignInWaitsForRacingSignup(t *testing.T) {
	var calls sync.Mutex
	first := true
	s, ctx, db, _ := identityHost(t, Options{SocialSignup: true, SignupUsername: func(ctx context.Context, id Identity) (string, error) {
		// The first holds its transaction open while the second reads
		// the identity; the second checks the username after the first
		// commits.
		calls.Lock()
		delay := 600 * time.Millisecond
		if first {
			delay = 200 * time.Millisecond
		}
		first = false
		calls.Unlock()
		time.Sleep(delay)
		return DefaultSignupUsername(ctx, id)
	}}, nil)
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	start := make(chan struct{})
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := s.LoginIdentity(ctx, ada())
			errs <- err
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	var users int64
	db.Raw("SELECT count(*) FROM accounts_users").Scan(&users)
	if users != 1 {
		t.Fatal(users)
	}
}

func TestIdentityOptionsValidate(t *testing.T) {
	if err := (Options{GoogleClientID: "id"}).Validate(); err == nil {
		t.Fatal("client id without secret accepted")
	}
	if err := (Options{GoogleClientID: "id", GoogleClientSecret: "secret"}).Validate(); err != nil {
		t.Fatal(err)
	}
	if _, err := (&Service{}).LoginIdentity(context.Background(), Identity{Provider: "google"}); err == nil {
		t.Fatal("identity without subject accepted")
	}
}

package accounts

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"
)

// Identity is an external sign-in verified by a provider, such as the claims
// of an OpenID Connect ID token. Provider and Subject identify it: the
// subject is stable for the provider, unlike the email address.
type Identity struct {
	// Provider is the configured provider name, such as "google".
	Provider string
	// Subject is the provider's stable user identifier (the OIDC "sub").
	Subject       string
	Email         string
	EmailVerified bool
	Name          string
	GivenName     string
	FamilyName    string
	Picture       string
	// Claims holds every verified claim. It is stored as JSON on the linked
	// identity and refreshed on each sign-in.
	Claims map[string]any
}

// LinkedIdentity is an identity stored for a user.
type LinkedIdentity struct {
	Provider      string
	Subject       string
	Email         string
	EmailVerified bool
	Created       time.Time
	LastLogin     *time.Time
}

var (
	// ErrIdentityNotLinked is returned when no user is linked to an identity
	// and the service may not create or link one (see Options.SocialSignup
	// and Options.LinkVerifiedEmail).
	ErrIdentityNotLinked = errors.New("accounts: identity is not linked to an account")
	// ErrIdentityConflict is returned when the identity belongs to another
	// user, or a new account's username is already taken.
	ErrIdentityConflict = errors.New("accounts: identity conflicts with another account")
	// ErrLastCredential is returned by UnlinkIdentity when removing the
	// identity would leave the user without any way to sign in.
	ErrLastCredential = errors.New("accounts: cannot remove the only sign-in method")
)

// unusablePrefix marks a password hash that never matches, for accounts
// created by an external identity. bcrypt hashes start with "$".
const unusablePrefix = "!"

func unusablePassword() string { return unusablePrefix + rand.Text() }

// HasUsablePassword reports whether the user can sign in with a password.
// Accounts created by an external identity have none until they reset it.
func (u User) HasUsablePassword() bool {
	return u.PasswordHash != "" && !strings.HasPrefix(u.PasswordHash, unusablePrefix)
}

// DefaultSignupUsername uses the verified email address, lower-cased, as the
// username of an account created by an external identity.
func DefaultSignupUsername(_ context.Context, id Identity) (string, error) {
	if !id.EmailVerified {
		return "", fmt.Errorf("%w: email is not verified", ErrIdentityNotLinked)
	}
	address, err := mail.ParseAddress(id.Email)
	if err != nil || address.Address != id.Email {
		return "", fmt.Errorf("%w: invalid email", ErrIdentityNotLinked)
	}
	return strings.ToLower(id.Email), nil
}

func (id Identity) validate() error {
	if id.Provider == "" || id.Subject == "" || len(id.Provider) > 64 || len(id.Subject) > 255 {
		return errors.New("accounts: identity requires a provider and subject")
	}
	return nil
}

func (id Identity) claimsJSON() (string, error) {
	claims := id.Claims
	if claims == nil {
		claims = map[string]any{}
	}
	b, err := json.Marshal(claims)
	return string(b), err
}

// LoginIdentity signs in with a verified external identity and returns a new
// session token, like Login. Callers must have verified the identity (the
// browser OIDC flow does). In one transaction it:
//
//   - signs in the user already linked to the identity, refreshing its email
//     and claims;
//   - otherwise links it to the existing user whose username equals the
//     verified email, when Options.LinkVerifiedEmail is set;
//   - otherwise creates a user named by Options.SignupUsername (default:
//     the verified email) with no usable password, when Options.SocialSignup
//     is set.
//
// A new user emits UserCreated; a new link emits IdentityLinked, the place
// to create a profile from the identity's claims; every sign-in emits
// LoggedIn. Disabled users are rejected with ErrCredentials. Rejections
// emit LoginFailed with the identity's provider and email.
func (s *Service) LoginIdentity(ctx context.Context, id Identity) (string, error) {
	raw, _, err := s.loginIdentityAndEmit(ctx, id)
	return raw, err
}

func (s *Service) loginIdentityAndEmit(ctx context.Context, id Identity) (string, int64, error) {
	if err := id.validate(); err != nil {
		return "", 0, err
	}
	var raw string
	var userID int64
	var err error
	// Two first sign-ins racing on one identity or username: the loser hits
	// a unique violation and retries, and then finds the winner's link.
	for attempt := 0; attempt < 3; attempt++ {
		raw, userID, err = s.loginIdentity(ctx, id)
		if !uniqueViolation(err) {
			break
		}
	}
	if uniqueViolation(err) {
		err = fmt.Errorf("%w: %v", ErrIdentityConflict, err)
	}
	if err != nil && (errors.Is(err, ErrCredentials) || errors.Is(err, ErrIdentityNotLinked) || errors.Is(err, ErrIdentityConflict)) {
		if e := LoginFailed.Emit(ctx, LoginFailure{Username: id.Email, Provider: id.Provider}); e != nil {
			err = errors.Join(err, e)
		}
	}
	return raw, userID, err
}

func (s *Service) loginIdentity(ctx context.Context, id Identity) (string, int64, error) {
	raw := token()
	var userID int64
	err := database.Atomic(ctx, s.options.DB, func(tx *gorm.DB) error {
		u, e := s.authenticateTx(ctx, tx, Credentials{Identity: &id})
		if e != nil {
			return e
		}
		userID = u.ID
		if e := tx.Exec("DELETE FROM accounts_recovery WHERE user_id=?", u.ID).Error; e != nil {
			return e
		}
		if e := tx.Exec("INSERT INTO accounts_sessions(token,user_id,expires,backend) VALUES(?,?,?,?)", digest(raw), u.ID, time.Now().Add(s.options.SessionLifetime), u.AuthBackend).Error; e != nil {
			return e
		}
		if e := tx.Model(&User{}).Where("id=?", u.ID).Update("last_login", time.Now().UTC()).Error; e != nil {
			return e
		}
		return LoggedIn.Emit(ctx, Login{User: u, Backend: u.AuthBackend, Tx: tx})
	})
	if err != nil {
		return "", 0, err
	}
	return raw, userID, nil
}

func (s *Service) resolveIdentity(ctx context.Context, tx *gorm.DB, id Identity) (User, error) {
	claims, err := id.claimsJSON()
	if err != nil {
		return User{}, err
	}
	if e := lockIdentity(tx, id); e != nil {
		return User{}, e
	}
	var userID int64
	if e := tx.Raw("SELECT user_id FROM accounts_identities WHERE provider=? AND subject=? FOR UPDATE", id.Provider, id.Subject).Scan(&userID).Error; e != nil {
		return User{}, e
	}
	var u User
	if userID == 0 {
		var created bool
		var e error
		if u, created, e = s.signupIdentity(ctx, tx, id); e != nil {
			return User{}, e
		}
		if e := insertIdentity(tx, u.ID, id, claims, true); e != nil {
			return User{}, e
		}
		if e := IdentityLinked.Emit(ctx, IdentityLink{UserID: u.ID, Identity: id, Created: created, Tx: tx}); e != nil {
			return User{}, e
		}
	} else {
		if e := tx.Raw("SELECT * FROM accounts_users WHERE id=? FOR UPDATE", userID).Scan(&u).Error; e != nil {
			return User{}, e
		}
		if e := tx.Exec("UPDATE accounts_identities SET email=?, email_verified=?, claims=?::jsonb, last_login=now() WHERE provider=? AND subject=?", id.Email, id.EmailVerified, claims, id.Provider, id.Subject).Error; e != nil {
			return User{}, e
		}
	}
	if u.ID == 0 || !u.Active {
		return User{}, ErrCredentials
	}
	u.AuthBackend = "oidc:" + id.Provider
	return u, nil
}

// signupIdentity finds or creates the user for an unlinked identity.
func (s *Service) signupIdentity(ctx context.Context, tx *gorm.DB, id Identity) (User, bool, error) {
	var u User
	// A provider-verified email proves control of the address, so a pending
	// registration of it by someone else gives way.
	if id.EmailVerified && id.Email != "" {
		if e := releasePendingRegistrations(tx, id.Email); e != nil {
			return User{}, false, e
		}
	}
	if s.options.LinkVerifiedEmail && id.EmailVerified && id.Email != "" {
		// First conjunct matches the accounts_users_username_normalized index;
		// second preserves exact whitespace semantics.
		if e := tx.Raw("SELECT * FROM accounts_users WHERE lower(btrim(username))=lower(btrim(?)) AND lower(username)=lower(?) ORDER BY id LIMIT 1 FOR UPDATE", id.Email, id.Email).Scan(&u).Error; e != nil {
			return User{}, false, e
		}
		if u.ID != 0 {
			return u, false, nil
		}
	}
	if !s.options.SocialSignup {
		return User{}, false, ErrIdentityNotLinked
	}
	username, err := s.signupUsername(ctx, id)
	if err != nil {
		return User{}, false, err
	}
	if username == "" {
		return User{}, false, fmt.Errorf("%w: empty username", ErrIdentityNotLinked)
	}
	var taken bool
	if e := tx.Raw("SELECT EXISTS(SELECT 1 FROM accounts_users WHERE lower(btrim(username))=lower(btrim(?)))", username).Scan(&taken).Error; e != nil {
		return User{}, false, e
	}
	if taken {
		return User{}, false, fmt.Errorf("%w: username is taken", ErrIdentityConflict)
	}
	// Only an address the provider verified becomes the account's email (and
	// is then marked verified); otherwise a custom SignupUsername could claim
	// someone else's address.
	email := ""
	if id.EmailVerified {
		email = strings.ToLower(strings.TrimSpace(id.Email))
	}
	u = User{Username: strings.ToLower(strings.TrimSpace(username)), Email: email, PasswordHash: unusablePassword(), Active: true}
	if e := tx.Create(&u).Error; e != nil {
		return User{}, false, e
	}
	if e := UserCreated.Emit(ctx, UserCreation{User: u, Tx: tx}); e != nil {
		return User{}, false, e
	}
	return u, true, nil
}

func (s *Service) signupUsername(ctx context.Context, id Identity) (string, error) {
	if s.options.SignupUsername != nil {
		return s.options.SignupUsername(ctx, id)
	}
	return DefaultSignupUsername(ctx, id)
}

// lockIdentity serializes transactions working on one identity until they
// commit. Without it, a first sign-in racing another could read the identity
// before the other transaction commits and its new username after, and
// report a false conflict: READ COMMITTED takes a snapshot per statement, and
// FOR UPDATE cannot lock a row that does not exist yet. Statements after the
// lock see whatever the previous holder committed.
func lockIdentity(tx *gorm.DB, id Identity) error {
	return tx.Exec("SELECT pg_advisory_xact_lock(hashtextextended('cicadel.accounts.identity:' || ? || chr(10) || ?, 0))", id.Provider, id.Subject).Error
}

func insertIdentity(tx *gorm.DB, userID int64, id Identity, claims string, login bool) error {
	var last any
	if login {
		last = gorm.Expr("now()")
	}
	return tx.Exec("INSERT INTO accounts_identities(user_id,provider,subject,email,email_verified,claims,last_login) VALUES(?,?,?,?,?,?::jsonb,?)", userID, id.Provider, id.Subject, id.Email, id.EmailVerified, claims, last).Error
}

// LinkIdentity links a verified external identity to an active user, for
// example when a signed-in user connects Google from the account page. It
// emits IdentityLinked. Linking an identity the user already has refreshes
// it; one linked to another user returns ErrIdentityConflict.
func (s *Service) LinkIdentity(ctx context.Context, userID int64, id Identity) error {
	if err := id.validate(); err != nil {
		return err
	}
	claims, err := id.claimsJSON()
	if err != nil {
		return err
	}
	err = database.Atomic(ctx, s.options.DB, func(tx *gorm.DB) error {
		// Identity lock before the user row, in the same order as sign-in.
		if e := lockIdentity(tx, id); e != nil {
			return e
		}
		var u User
		if e := tx.Raw("SELECT * FROM accounts_users WHERE id=? FOR UPDATE", userID).Scan(&u).Error; e != nil {
			return e
		}
		if u.ID == 0 || !u.Active {
			return ErrCredentials
		}
		var owner int64
		if e := tx.Raw("SELECT user_id FROM accounts_identities WHERE provider=? AND subject=? FOR UPDATE", id.Provider, id.Subject).Scan(&owner).Error; e != nil {
			return e
		}
		switch owner {
		case 0:
			if e := insertIdentity(tx, userID, id, claims, false); e != nil {
				return e
			}
			return IdentityLinked.Emit(ctx, IdentityLink{UserID: userID, Identity: id, Tx: tx})
		case userID:
			return tx.Exec("UPDATE accounts_identities SET email=?, email_verified=?, claims=?::jsonb WHERE provider=? AND subject=?", id.Email, id.EmailVerified, claims, id.Provider, id.Subject).Error
		default:
			return ErrIdentityConflict
		}
	})
	if uniqueViolation(err) {
		return fmt.Errorf("%w: %v", ErrIdentityConflict, err)
	}
	return err
}

// UnlinkIdentity removes one of a user's identities. It refuses with
// ErrLastCredential when the user has no usable password and no other
// identity. Removing an identity that is not the user's is a no-op.
func (s *Service) UnlinkIdentity(ctx context.Context, userID int64, provider, subject string) error {
	return database.Atomic(ctx, s.options.DB, func(tx *gorm.DB) error {
		var u User
		if e := tx.Raw("SELECT * FROM accounts_users WHERE id=? FOR UPDATE", userID).Scan(&u).Error; e != nil {
			return e
		}
		if u.ID == 0 {
			return gorm.ErrRecordNotFound
		}
		if !u.HasUsablePassword() {
			var others int64
			if e := tx.Raw("SELECT count(*) FROM accounts_identities WHERE user_id=? AND NOT (provider=? AND subject=?)", userID, provider, subject).Scan(&others).Error; e != nil {
				return e
			}
			if others == 0 {
				return ErrLastCredential
			}
		}
		return tx.Exec("DELETE FROM accounts_identities WHERE user_id=? AND provider=? AND subject=?", userID, provider, subject).Error
	})
}

// Identities lists a user's linked identities, oldest first.
func (s *Service) Identities(ctx context.Context, userID int64) ([]LinkedIdentity, error) {
	var out []LinkedIdentity
	err := s.options.DB.WithContext(ctx).Raw("SELECT provider, subject, email, email_verified, created, last_login FROM accounts_identities WHERE user_id=? ORDER BY created, id", userID).Scan(&out).Error
	return out, err
}

func uniqueViolation(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505" || errors.Is(err, gorm.ErrDuplicatedKey)
}

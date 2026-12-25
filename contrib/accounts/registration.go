package accounts

import (
	"context"
	"errors"
	"net/mail"
	"strings"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/database"
	"gorm.io/gorm"
)

func verifiedAddress(raw string) (string, error) {
	address := strings.ToLower(strings.TrimSpace(raw))
	parsed, err := mail.ParseAddress(address)
	if err != nil || parsed.Address != address {
		return "", ErrCredentials
	}
	return address, nil
}

// lockAddress serializes registration work on one address; the unique indexes
// remain the final guard.
func lockAddress(tx *gorm.DB, address string) error {
	return tx.Exec("SELECT pg_advisory_xact_lock(hashtextextended('accounts:register:' || ?, 0))", address).Error
}

// releasePendingRegistrations deletes the pending, never-verified registrations
// that hold address. Call it inside the transaction of an action that proves
// control of the address (a provider-verified email or a confirmed email
// change), so someone else's pending claim never blocks the address owner.
func releasePendingRegistrations(tx *gorm.DB, address string) error {
	address = strings.ToLower(strings.TrimSpace(address))
	if address == "" {
		return nil
	}
	if err := lockAddress(tx, address); err != nil {
		return err
	}
	return tx.Exec(`DELETE FROM accounts_users WHERE (lower(btrim(username))=? OR lower(btrim(email))=?)
 AND registration_expires IS NOT NULL AND NOT active AND NOT email_verified`, address, address).Error
}

func (s *Service) verificationToken() (string, error) {
	if s.options.VerificationSigner == nil {
		return "", errors.New("verification signer is not configured")
	}
	return s.options.VerificationSigner.Sign([]byte(token()))
}

// Register starts a registration for an address that has no account, or adds
// another pending claim to a registration that has not been verified yet. Each
// claim keeps its own password hash beside its own single-use link, so the
// account becomes active only through VerifyEmail with the link and the
// password chosen in that registration: whoever reads the mailbox must also be
// the person who chose the password. A pending registration expires
// VerificationLifetime after it was first created; later claims and resends
// never extend it, and registering after it expired starts afresh. Cleanup
// deletes expired ones, and a verified OIDC sign-in or a confirmed email
// change to the address supersedes them. An address that belongs to an
// account (active, verified or disabled by an administrator) is left
// untouched and its holder is told through NotifyExistingAccount, so both
// cases make one delivery. Public adapters return a uniform response.
func (s *Service) Register(ctx context.Context, email, password string) error {
	if !s.options.RegistrationEnabled {
		return ErrForbidden
	}
	address, err := verifiedAddress(email)
	if err != nil {
		return err
	}
	u := User{Username: address, Email: address, Active: false, DateJoined: time.Now().UTC()}
	h, err := s.hashForUser(ctx, password, u)
	if err != nil {
		return err
	}
	raw, err := s.verificationToken()
	if err != nil {
		return err
	}
	expires := time.Now().Add(s.options.VerificationLifetime)
	claimed := false
	var holder User
	err = database.Atomic(ctx, s.options.DB, func(tx *gorm.DB) error {
		if e := lockAddress(tx, address); e != nil {
			return e
		}
		var existing User
		if e := tx.Raw("SELECT * FROM accounts_users WHERE lower(btrim(username))=? OR lower(btrim(email))=? ORDER BY id LIMIT 1 FOR UPDATE", address, address).Scan(&existing).Error; e != nil {
			return e
		}
		if existing.ID != 0 {
			var state struct {
				Pending, Expired bool
				Expires          *time.Time
			}
			if e := tx.Raw("SELECT registration_expires IS NOT NULL AND NOT active AND NOT email_verified AS pending, COALESCE(registration_expires<=now(), false) AS expired, registration_expires AS expires FROM accounts_users WHERE id=?", existing.ID).Scan(&state).Error; e != nil {
				return e
			}
			if !state.Pending {
				holder = existing
				return nil
			}
			if state.Expired {
				// An expired registration is released and this one starts
				// afresh, so re-registering never renews a pending claim.
				if e := tx.Exec("DELETE FROM accounts_users WHERE id=?", existing.ID).Error; e != nil {
					return e
				}
				existing = User{}
			} else {
				u = existing
				// A later claim never outlives the registration it joins.
				if state.Expires != nil && state.Expires.Before(expires) {
					expires = *state.Expires
				}
			}
		}
		if existing.ID == 0 {
			// The account has no usable password until a claim is verified.
			u.PasswordHash = unusablePassword()
			if e := tx.Create(&u).Error; e != nil {
				return e
			}
			if e := tx.Exec("UPDATE accounts_users SET email_verified=false, registration_expires=? WHERE id=?", expires, u.ID).Error; e != nil {
				return e
			}
			// A pending registration emits Registered only. UserCreated
			// follows when it is verified, so applications do not attach
			// rows to accounts that may never exist.
		}
		if e := tx.Exec("INSERT INTO accounts_verifications(token,user_id,purpose,expires,password_hash) VALUES(?,?,'registration',?,?)", digest(raw), u.ID, expires, h).Error; e != nil {
			return e
		}
		claimed = true
		return Registered.Emit(ctx, Registration{UserID: u.ID, Tx: tx})
	})
	if err != nil {
		return err
	}
	if !claimed {
		// Equal work for an address that has an account: one delivery,
		// telling its holder instead of creating a claim.
		return s.options.NotifyExistingAccount(ctx, holder)
	}
	return s.options.DeliverVerification(ctx, u, raw)
}

// VerifyEmail consumes a signed single-use registration link and activates the
// pending account with the password chosen in that registration. password
// must match it, so a link delivered for someone else's registration of the
// address cannot activate the account. On success every other pending claim
// for the address is discarded.
func (s *Service) VerifyEmail(ctx context.Context, raw, password string) error {
	if s.options.VerificationSigner == nil {
		return ErrCredentials
	}
	if _, err := s.options.VerificationSigner.Verify(raw, s.options.VerificationLifetime); err != nil {
		return ErrCredentials
	}
	tokenHash := digest(raw)
	var claim struct {
		UserID       int64
		PasswordHash string
	}
	if err := s.options.DB.WithContext(ctx).Raw("SELECT user_id, password_hash FROM accounts_verifications WHERE token=? AND purpose='registration' AND expires>now()", tokenHash).Scan(&claim).Error; err != nil {
		return err
	}
	if claim.UserID == 0 || claim.PasswordHash == "" {
		return ErrCredentials
	}
	if _, err := s.verify(ctx, claim.PasswordHash, password); err != nil {
		return err
	}
	return database.Atomic(ctx, s.options.DB, func(tx *gorm.DB) error {
		var locked struct {
			UserID       int64
			PasswordHash string
		}
		if err := tx.Raw("SELECT user_id, password_hash FROM accounts_verifications WHERE token=? AND purpose='registration' AND expires>now() FOR UPDATE", tokenHash).Scan(&locked).Error; err != nil {
			return err
		}
		if locked.UserID == 0 || locked.UserID != claim.UserID || locked.PasswordHash != claim.PasswordHash {
			return ErrCredentials
		}
		result := tx.Exec("UPDATE accounts_users SET active=true,email_verified=true,registration_expires=NULL,password_hash=? WHERE id=? AND NOT active AND NOT email_verified AND registration_expires>now()", locked.PasswordHash, locked.UserID)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrCredentials
		}
		if err := tx.Exec("DELETE FROM accounts_verifications WHERE user_id=? AND purpose='registration'", locked.UserID).Error; err != nil {
			return err
		}
		var created User
		if err := tx.Raw("SELECT * FROM accounts_users WHERE id=?", locked.UserID).Scan(&created).Error; err != nil {
			return err
		}
		if err := UserCreated.Emit(ctx, UserCreation{User: created, Tx: tx}); err != nil {
			return err
		}
		return EmailVerified.Emit(ctx, Verification{UserID: locked.UserID, Tx: tx})
	})
}

// ResendVerification replaces the newest pending registration link for an
// address. The new link still requires that registration's password. It is a
// no-op for unknown, active, verified or administratively disabled accounts;
// callers should rate limit it.
func (s *Service) ResendVerification(ctx context.Context, email string) error {
	if !s.options.RegistrationEnabled {
		return ErrForbidden
	}
	address, err := verifiedAddress(email)
	if err != nil {
		return nil
	}
	raw, err := s.verificationToken()
	if err != nil {
		return err
	}
	var u User
	err = database.Atomic(ctx, s.options.DB, func(tx *gorm.DB) error {
		if e := tx.Raw("SELECT * FROM accounts_users WHERE lower(btrim(username))=? AND registration_expires>now() AND NOT active AND NOT email_verified FOR UPDATE", address).Scan(&u).Error; e != nil {
			return e
		}
		if u.ID == 0 {
			return nil
		}
		var newest struct {
			Token        string
			PasswordHash string
		}
		if e := tx.Raw("SELECT token, password_hash FROM accounts_verifications WHERE user_id=? AND purpose='registration' ORDER BY expires DESC LIMIT 1", u.ID).Scan(&newest).Error; e != nil {
			return e
		}
		if newest.Token == "" {
			u = User{}
			return nil
		}
		if e := tx.Exec("DELETE FROM accounts_verifications WHERE token=?", newest.Token).Error; e != nil {
			return e
		}
		// The new link never outlives the registration; resending does not
		// renew it.
		return tx.Exec("INSERT INTO accounts_verifications(token,user_id,purpose,expires,password_hash) VALUES(?,?,'registration',least(?::timestamptz,(SELECT registration_expires FROM accounts_users WHERE id=?)),?)", digest(raw), u.ID, time.Now().Add(s.options.VerificationLifetime), u.ID, newest.PasswordHash).Error
	})
	if err != nil || u.ID == 0 {
		return err
	}
	return s.options.DeliverVerification(ctx, u, raw)
}

// RequestEmailChange sends a confirmation link to a new address and a notice
// to the old one. The stored address stays authoritative until confirmation.
func (s *Service) RequestEmailChange(ctx context.Context, raw, nextEmail string) error {
	if s.options.DeliverEmailChange == nil || s.options.NotifyOldEmail == nil {
		return errors.New("email change delivery is not configured")
	}
	u, err := s.ownSession(ctx, raw)
	if err != nil {
		return err
	}
	address, err := verifiedAddress(nextEmail)
	if err != nil {
		return err
	}
	if address == u.Email {
		return ErrCredentials
	}
	challenge, err := s.verificationToken()
	if err != nil {
		return err
	}
	err = database.Atomic(ctx, s.options.DB, func(tx *gorm.DB) error {
		if e := tx.Exec("DELETE FROM accounts_verifications WHERE user_id=? AND purpose='email_change'", u.ID).Error; e != nil {
			return e
		}
		return tx.Exec("INSERT INTO accounts_verifications(token,user_id,purpose,pending_email,expires) VALUES(?,?,'email_change',?,?)", digest(challenge), u.ID, address, time.Now().Add(s.options.VerificationLifetime)).Error
	})
	if err != nil {
		return err
	}
	if err = s.options.DeliverEmailChange(ctx, u, address, challenge); err != nil {
		_ = s.options.DB.WithContext(ctx).Exec("DELETE FROM accounts_verifications WHERE token=?", digest(challenge)).Error
		return err
	}
	return s.options.NotifyOldEmail(ctx, u, address)
}

// ConfirmEmailChange consumes one signed link and moves the verified address.
// A concurrent claim of that address fails under PostgreSQL's unique index.
func (s *Service) ConfirmEmailChange(ctx context.Context, raw string) error {
	if s.options.VerificationSigner == nil {
		return ErrCredentials
	}
	if _, err := s.options.VerificationSigner.Verify(raw, s.options.VerificationLifetime); err != nil {
		return ErrCredentials
	}
	return database.Atomic(ctx, s.options.DB, func(tx *gorm.DB) error {
		var claim struct {
			UserID       int64
			PendingEmail string
		}
		if err := tx.Raw("DELETE FROM accounts_verifications WHERE token=? AND purpose='email_change' AND expires>now() RETURNING user_id,pending_email", digest(raw)).Scan(&claim).Error; err != nil {
			return err
		}
		if claim.UserID == 0 {
			return ErrCredentials
		}
		// The confirmed link proves control of the new address, so someone
		// else's pending registration of it gives way.
		if err := releasePendingRegistrations(tx, claim.PendingEmail); err != nil {
			return err
		}
		result := tx.Exec("UPDATE accounts_users SET username=CASE WHEN username=email THEN ? ELSE username END,email=?,email_verified=true WHERE id=? AND active", claim.PendingEmail, claim.PendingEmail, claim.UserID)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrCredentials
		}
		return EmailVerified.Emit(ctx, Verification{UserID: claim.UserID, Tx: tx})
	})
}

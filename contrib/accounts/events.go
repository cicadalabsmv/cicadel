package accounts

import (
	"context"
	"github.com/cicadalabsmv/cicadel/pkg/events"
	"gorm.io/gorm"
)

// Account events. Subscribe from another installed app with, for example,
// accounts.LoggedIn.Handle(fn) in its App.Subscriptions; Descriptor and
// Service.App declare them.
//
// Events carrying Tx are emitted inside the transaction that made the change.
// Handlers do their database work through Tx, so it commits or rolls back with
// the account change, and a handler error rolls the change back and is
// returned to the caller. Defer side effects such as email until commit with
// database.OnCommit(e.Tx, fn). Never retain Tx after the handler returns.
var (
	// UserCreated is emitted after a user row is inserted by Service.Create
	// or CreateUser, the admin or an OIDC sign-up, and when a self-service
	// registration is verified. A pending registration emits Registered only.
	UserCreated = events.New[UserCreation]("accounts", "user_created")
	// LoggedIn is emitted by Service.Login, and so by browser and JSON
	// sign-in, after the session row is inserted.
	LoggedIn = events.New[Login]("accounts", "logged_in")
	// LoginFailed is emitted by Service.Login when credentials are rejected
	// (ErrCredentials), including for unknown or disabled users. It is not
	// emitted for database or backend errors. A handler error is joined to
	// ErrCredentials. Use it for auditing or throttling; it never carries the
	// password.
	LoginFailed = events.New[LoginFailure]("accounts", "login_failed")
	// LoggedOut is emitted by Service.Logout, and so by browser and JSON
	// sign-out, after the session row is deleted. Signing in again in the
	// same browser ends the previous session and emits it too.
	LoggedOut = events.New[Logout]("accounts", "logged_out")
	// PasswordChanged is emitted by ChangePassword and ResetPassword after the
	// hash is replaced and the user's sessions and recovery tokens deleted.
	PasswordChanged = events.New[PasswordChange]("accounts", "password_changed")
	PasswordReset   = events.New[PasswordChange]("accounts", "password_reset")
	Registered      = events.New[Registration]("accounts", "registered")
	EmailVerified   = events.New[Verification]("accounts", "email_verified")
	// IdentityLinked is emitted when an external identity is linked to a
	// user: by LoginIdentity on a first sign-in (after UserCreated when it
	// created the user) and by LinkIdentity. It is the place to create or
	// fill an application profile from the identity's claims.
	IdentityLinked = events.New[IdentityLink]("accounts", "identity_linked")
	// ImpersonationStarted is emitted by Service.Impersonate after the audit
	// row and the impersonation session are inserted.
	ImpersonationStarted = events.New[ImpersonationEvent]("accounts", "impersonation_started")
	// ImpersonationEnded is emitted when an impersonation ends: by
	// EndImpersonation, logout of the impersonation session, or the actor
	// losing superuser or being disabled. Expiry alone emits nothing.
	ImpersonationEnded          = events.New[ImpersonationEvent]("accounts", "impersonation_ended")
	APITokenCreated             = events.New[APITokenEvent]("accounts", "api_token_created")
	APITokenRevoked             = events.New[APITokenEvent]("accounts", "api_token_revoked")
	APITokenUsedAfterRevocation = events.New[APITokenEvent]("accounts", "api_token_used_after_revocation")
	GrantsChanged               = events.New[GrantChange]("accounts", "grants_changed")
)

// Events lists the declarations of the accounts app.
func Events() []events.Declaration {
	return []events.Declaration{UserCreated, LoggedIn, LoginFailed, LoggedOut, PasswordChanged, PasswordReset, Registered, EmailVerified, IdentityLinked, ImpersonationStarted, ImpersonationEnded, GrantsChanged, APITokenCreated, APITokenRevoked, APITokenUsedAfterRevocation}
}

// GrantChange is emitted inside the grant transaction; subscribers can write
// an atomic audit record through Tx.
type GrantChange struct {
	Kind            string
	GroupID, UserID int64
	Permission      string
	Added           bool
	Tx              *gorm.DB
}

func recordGrantChange(ctx context.Context, change GrantChange) error {
	var actor any
	if u, ok := UserFromContext(ctx); ok {
		actor = u.ID
	}
	result := change.Tx.WithContext(ctx).Exec(`INSERT INTO accounts_grant_audit(actor_id,kind,group_id,user_id,permission,added)
VALUES(?,?,?,?,?,?)`, actor, change.Kind, nullableID(change.GroupID), nullableID(change.UserID), change.Permission, change.Added)
	if result.Error != nil {
		return result.Error
	}
	return GrantsChanged.Emit(ctx, change)
}

func nullableID(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}

type Registration struct {
	UserID int64
	Tx     *gorm.DB
}
type Verification struct {
	UserID int64
	Tx     *gorm.DB
}

// UserCreation is the UserCreated payload.
type UserCreation struct {
	User User
	Tx   *gorm.DB
}

// Login is the LoggedIn payload.
type Login struct {
	User    User
	Backend string
	Tx      *gorm.DB
}

// LoginFailure is the LoginFailed payload. Username is the submitted,
// untrusted value: escape it when displaying and bound it when storing.
// Provider is set when an external identity was rejected; Username is then
// the identity's email.
type LoginFailure struct {
	Username string
	Provider string
}

// Logout is the LoggedOut payload.
type Logout struct {
	UserID int64
	Tx     *gorm.DB
}

// PasswordChange is the PasswordChanged payload. Reset reports a recovery
// token reset rather than a signed-in change.
type PasswordChange struct {
	UserID int64
	Reset  bool
	Tx     *gorm.DB
}

// IdentityLink is the IdentityLinked payload. Created reports that
// LoginIdentity created the user for this identity.
type IdentityLink struct {
	UserID   int64
	Identity Identity
	Created  bool
	Tx       *gorm.DB
}

// APITokenEvent contains no credential material.
type APITokenEvent struct {
	ID     string
	UserID int64
	Tx     *gorm.DB
}

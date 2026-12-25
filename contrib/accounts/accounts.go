// Package accounts provides first-party PostgreSQL accounts through the public app contract.
package accounts

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"runtime"
	"strings"
	"time"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/contrib/accounts/accountui"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/middleware/ratelimit"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/signing"
	"gorm.io/gorm"
)

var ErrCredentials = errors.New("invalid credentials")

//go:embed all:migrations
var migrations embed.FS

type User struct {
	ID         int64
	Username   string
	Email      string
	FirstName  string
	LastName   string
	DateJoined time.Time
	LastLogin  *time.Time
	// AuthBackend identifies the backend that authenticated this value.
	AuthBackend  string `gorm:"->;column:auth_backend" json:"-"`
	PasswordHash string `json:"-"`
	Active       bool
	// Staff is an application flag for back-office access; it grants no
	// permission by itself. Set it with SetStaff.
	Staff bool
	// Superuser has every permission while active and may impersonate other
	// users. Set it with SetSuperuser.
	Superuser bool
}

// IsAuthenticated also works for the anonymous zero User returned by CurrentUser.
func (u User) IsAuthenticated() bool { return u.ID != 0 && u.Active }

func (User) TableName() string { return "accounts_users" }

// Backend verifies credentials and returns an existing local user ID. Disabled
// users are rejected centrally, including when a custom backend accepts them.
type Backend func(context.Context, string, string) (int64, error)

// NamedBackend is tried in order. Return ErrCredentials to let the next
// backend try; any other error aborts authentication.
type NamedBackend struct {
	Name         string
	Authenticate Backend
}

// Credentials holds one credential kind. Identity must already have been
// verified by an OpenID Connect provider before an application supplies it.
type Credentials struct {
	Username, Password string
	Identity           *Identity
}

// AuthenticationMethod receives the account transaction. Return
// ErrCredentials when this method does not accept the credentials or rejects
// them, allowing the next method to run. Other errors abort the attempt.
type AuthenticationMethod struct {
	Name         string
	Authenticate func(context.Context, *gorm.DB, Credentials) (User, error)
}
type Policy func(context.Context, string) error

// Options configures the accounts service in Go. Tagged fields are typed
// package settings: a deployment may override tagged fields with
// CICADEL_ACCOUNTS_<TAG> through settings.NewPackage(options).Resolve("accounts", s.Env()).
type Options struct {
	// IdleTimeout limits inactivity; zero disables idle expiry.
	IdleTimeout time.Duration `setting:"IDLE_TIMEOUT"`
	DB          *gorm.DB
	// Cost is the bcrypt cost, 10–16; zero means 12.
	Cost int `setting:"BCRYPT_COST"`
	// PreferredHasher is "bcrypt" for existing projects; generated projects set
	// "argon2id". Hashers, when set, puts the preferred hasher first.
	PreferredHasher  string `setting:"PREFERRED_HASHER"`
	ArgonMemory      int    `setting:"ARGON_MEMORY"`
	ArgonIterations  int    `setting:"ARGON_ITERATIONS"`
	ArgonParallelism int    `setting:"ARGON_PARALLELISM"`
	// MaxConcurrentPasswordChecks limits password hashing and verification
	// per service. Zero uses GOMAXPROCS capped at four.
	MaxConcurrentPasswordChecks int `setting:"MAX_CONCURRENT_PASSWORD_CHECKS"`
	MinimumPasswordLength       int `setting:"MINIMUM_PASSWORD_LENGTH"`
	// CaseInsensitiveUsernames trims and lower-cases new usernames, refuses a
	// username that differs from an existing one only by case or surrounding
	// space, and lets sign-in and recovery match case-insensitively. False keeps
	// the released behavior: usernames are stored as given and matched exactly.
	// Generated projects enable it.
	CaseInsensitiveUsernames   bool `setting:"CASE_INSENSITIVE_USERNAMES"`
	StandardPasswordValidators bool `setting:"STANDARD_PASSWORD_VALIDATORS"`
	DisablePasswordSimilarity  bool `setting:"DISABLE_PASSWORD_SIMILARITY"`
	DisableCommonPasswords     bool `setting:"DISABLE_COMMON_PASSWORDS"`
	DisableNumericPasswords    bool `setting:"DISABLE_NUMERIC_PASSWORDS"`
	Hashers                    []PasswordHasher
	PasswordValidators         []PasswordValidator
	// SessionLifetime defaults to 24 hours and RecoveryLifetime to 30
	// minutes; both must be at least one minute.
	SessionLifetime       time.Duration `setting:"SESSION_LIFETIME"`
	RecoveryLifetime      time.Duration `setting:"RECOVERY_LIFETIME"`
	Policy                Policy
	Backend               Backend
	Backends              []NamedBackend
	AuthenticationMethods []AuthenticationMethod
	DeliverRecovery       func(context.Context, User, string) error
	// RecoverySigner signs new reset links; nil retains the released opaque
	// token workflow for existing applications.
	RecoverySigner *signing.Signer
	// AttemptLimits counts each public action by account and client address.
	// Existing deployments can add the limiters without changing service APIs.
	AttemptLimits AttemptLimits
	// RegistrationEnabled exposes public signup only when the host opts in.
	RegistrationEnabled  bool          `setting:"REGISTRATION_ENABLED"`
	VerificationLifetime time.Duration `setting:"VERIFICATION_LIFETIME"`
	VerificationSigner   *signing.Signer
	DeliverVerification  func(context.Context, User, string) error
	// NotifyExistingAccount tells the holder of an existing account that
	// someone tried to register its address. Required with
	// RegistrationEnabled: every registration then makes exactly one
	// delivery, so response timing does not reveal which addresses have
	// accounts.
	NotifyExistingAccount func(context.Context, User) error
	DeliverEmailChange    func(context.Context, User, string, string) error
	NotifyOldEmail        func(context.Context, User, string) error

	// GoogleClientID and GoogleClientSecret enable "Continue with Google"
	// on the account pages (see Pages.PublicURL). Set both or neither.
	GoogleClientID     string `setting:"GOOGLE_CLIENT_ID"`
	GoogleClientSecret string `setting:"GOOGLE_CLIENT_SECRET,secret"`
	// SocialSignup lets an external identity that is not linked to any user
	// create a new account (named by SignupUsername). Off by default: only
	// identities already linked, or matched by LinkVerifiedEmail, sign in.
	SocialSignup bool `setting:"SOCIAL_SIGNUP"`
	// LinkVerifiedEmail links an unlinked identity to the existing user
	// whose username equals its email (case-insensitively), when the
	// provider reports the email verified. Enable it only when usernames are
	// verified email addresses and you trust the provider's verification.
	LinkVerifiedEmail bool `setting:"LINK_VERIFIED_EMAIL"`
	// SignupUsername names accounts created by SocialSignup; nil selects
	// DefaultSignupUsername (the verified email, lower-cased).
	SignupUsername func(context.Context, Identity) (string, error)
}
type Service struct {
	options       Options
	dummyHashes   []string
	passwordSlots chan struct{}
}

type AttemptLimits struct{ Login, Recovery, Registration *ratelimit.Limiter }

// Validate checks the configurable values; zero values select defaults.
// Errors name the setting, never its value.
func (o Options) Validate() error {
	methodNames := map[string]bool{}
	for _, m := range o.AuthenticationMethods {
		if m.Name == "" || m.Authenticate == nil || methodNames[m.Name] {
			return errors.New("authentication methods need unique names and functions")
		}
		methodNames[m.Name] = true
	}
	seen := map[string]bool{}
	for _, b := range o.Backends {
		if b.Name == "" || b.Authenticate == nil || seen[b.Name] {
			return errors.New("authentication backends need unique names and functions")
		}
		seen[b.Name] = true
	}
	if o.Backend != nil && len(o.Backends) != 0 {
		return errors.New("configure Backend or Backends, not both")
	}
	if o.MaxConcurrentPasswordChecks < 0 {
		return errors.New("max concurrent password checks cannot be negative")
	}
	if o.Cost != 0 && (o.Cost < 10 || o.Cost > 16) {
		return errors.New("bcrypt cost must be 10–16")
	}
	if o.PreferredHasher != "" && o.PreferredHasher != "bcrypt" && o.PreferredHasher != "argon2id" {
		return errors.New("preferred hasher must be bcrypt or argon2id")
	}
	if o.ArgonMemory != 0 && (o.ArgonMemory < 19456 || o.ArgonMemory > 65536) {
		return errors.New("argon memory must be 19456–65536 KiB")
	}
	if o.ArgonIterations != 0 && (o.ArgonIterations < 2 || o.ArgonIterations > 6) {
		return errors.New("argon iterations must be 2–6")
	}
	if o.ArgonParallelism != 0 && (o.ArgonParallelism < 1 || o.ArgonParallelism > 4) {
		return errors.New("argon parallelism must be 1–4")
	}
	if o.MinimumPasswordLength != 0 && (o.MinimumPasswordLength < 8 || o.MinimumPasswordLength > 128) {
		return errors.New("minimum password length must be 8–128")
	}
	seenHashers := map[string]bool{}
	for _, h := range o.Hashers {
		if h == nil || h.Name() == "" || seenHashers[h.Name()] {
			return errors.New("hashers need unique names and implementations")
		}
		seenHashers[h.Name()] = true
	}
	if len(o.Hashers) > 0 && o.PreferredHasher != "" && o.Hashers[0].Name() != o.PreferredHasher {
		return errors.New("first hasher must match preferred hasher")
	}
	for _, v := range o.PasswordValidators {
		if v == nil {
			return errors.New("password validators cannot be nil")
		}
	}
	if o.IdleTimeout < 0 {
		return errors.New("idle timeout cannot be negative")
	}
	if o.SessionLifetime != 0 && o.SessionLifetime < time.Minute || o.RecoveryLifetime != 0 && o.RecoveryLifetime < time.Minute {
		return errors.New("lifetimes must be at least one minute")
	}
	if o.VerificationLifetime < 0 || o.VerificationLifetime != 0 && o.VerificationLifetime < time.Minute {
		return errors.New("verification lifetime must be at least one minute")
	}
	if (o.GoogleClientID == "") != (o.GoogleClientSecret == "") {
		return errors.New("google client id and secret must both be set")
	}
	return nil
}

func New(o Options) (*Service, error) {
	if o.DB == nil || (o.DB.Dialector.Name() != "postgres" && o.DB.Dialector.Name() != "sqlite") {
		return nil, errors.New("accounts requires PostgreSQL or SQLite")
	}
	if err := o.Validate(); err != nil {
		return nil, err
	}
	if o.RegistrationEnabled && (o.VerificationSigner == nil || o.DeliverVerification == nil || o.NotifyExistingAccount == nil) {
		return nil, errors.New("registration requires verification signing, delivery and an existing-account notice")
	}
	if o.Cost == 0 && !security.UseFastTestPasswordHashing() {
		o.Cost = 12
	}
	if o.SessionLifetime == 0 {
		o.SessionLifetime = 24 * time.Hour
	}
	if o.RecoveryLifetime == 0 {
		o.RecoveryLifetime = 30 * time.Minute
	}
	if o.VerificationLifetime == 0 {
		o.VerificationLifetime = 24 * time.Hour
	}
	if o.MaxConcurrentPasswordChecks == 0 {
		o.MaxConcurrentPasswordChecks = min(runtime.GOMAXPROCS(0), 4)
	}
	s := &Service{options: o, passwordSlots: make(chan struct{}, o.MaxConcurrentPasswordChecks)}
	for _, hasher := range s.hashers() {
		dummy, e := hasher.Hash("cicadel-dummy-password")
		if e != nil {
			return nil, e
		}
		s.dummyHashes = append(s.dummyHashes, dummy)
	}
	return s, nil
}

// Descriptor exposes immutable migration metadata without opening a database.
func Descriptor() cicadel.App {
	m, _ := fs.Sub(migrations, "migrations")
	return cicadel.App{Name: "accounts", Manifest: &cicadel.Manifest{Module: modulePath, Version: moduleVersion(), API: cicadel.AppAPIVersion, Providers: []string{"postgres", "sqlite"}}, Migrations: m, Static: accountui.Static(), Events: Events()}
}
func (s *Service) App() cicadel.App {
	app := Descriptor()
	app.Commands = map[string]cicadel.Command{"api-token": s.apiTokenCommand, "cleanup": func(ctx context.Context, args []string) error {
		if len(args) != 0 {
			return errors.New("cleanup accepts no arguments")
		}
		return s.Cleanup(ctx)
	}}
	return app
}

func (s *Service) hash(ctx context.Context, password string) (string, error) {
	return s.hashForUser(ctx, password, User{})
}
func (s *Service) hashForUser(ctx context.Context, password string, u User) (string, error) {
	if e := s.validatePassword(ctx, password, u); e != nil {
		return "", e
	}
	return s.hashPassword(ctx, password)
}

// Create creates a regular user with the given username and password. It leaves
// User.Email empty even when username looks like an email address; call
// CreateUser with accounts.UserInput{Username, Email, Password, ...} when
// User.Email, names, or Staff/Superuser flags are needed.
func (s *Service) Create(ctx context.Context, username, password string) (User, error) {
	return s.CreateUser(ctx, UserInput{Username: username, Password: password})
}

// UserInput is the supported account creation contract. Application-specific
// fields belong in a profile table keyed by User.ID.
type UserInput struct {
	Username, Email, FirstName, LastName, Password string
	Staff, Superuser                               bool
}

// CreateUser atomically creates a regular or staff/superuser account and
// populates User.Email (trimmed and lowercased) when input.Email is non-empty.
// The username is stored as given unless Options.CaseInsensitiveUsernames is set.
func (s *Service) CreateUser(ctx context.Context, input UserInput) (User, error) {
	username, password := input.Username, input.Password
	if s.options.CaseInsensitiveUsernames {
		username = strings.ToLower(strings.TrimSpace(username))
	}
	if strings.TrimSpace(username) == "" {
		return User{}, errors.New("username required")
	}
	u := User{Username: username, Email: strings.ToLower(strings.TrimSpace(input.Email)), FirstName: strings.TrimSpace(input.FirstName), LastName: strings.TrimSpace(input.LastName), Active: true, Staff: input.Staff || input.Superuser, Superuser: input.Superuser, DateJoined: time.Now().UTC()}
	h, err := s.hashForUser(ctx, password, u)
	if err != nil {
		return User{}, err
	}
	u.PasswordHash = h
	err = database.Atomic(ctx, s.options.DB, func(tx *gorm.DB) error {
		if s.options.CaseInsensitiveUsernames {
			// Existing installations may hold case variants, so case-folded
			// uniqueness is checked here under a per-name lock rather than by
			// a unique index that would fail their migration.
			if tx.Dialector.Name() == "postgres" {
				if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtextextended('accounts:username:' || ?, 0))", username).Error; err != nil {
					return err
				}
			}
			var taken bool
			if err := tx.Raw("SELECT EXISTS(SELECT 1 FROM accounts_users WHERE lower(trim(username))=?)", username).Scan(&taken).Error; err != nil {
				return err
			}
			if taken {
				return gorm.ErrDuplicatedKey
			}
		}
		if err := tx.Create(&u).Error; err != nil {
			return err
		}
		return UserCreated.Emit(ctx, UserCreation{User: u, Tx: tx})
	})
	if err != nil {
		return User{}, err
	}
	return u, nil
}

// userByUsername finds the account a submitted username names. An exact match
// always wins, as in the released behavior. With CaseInsensitiveUsernames a
// trimmed, case-folded match is accepted only when exactly one account has it,
// so installations holding case variants never sign in to the wrong account.
// condition, when set, is an extra SQL condition such as "active".
func (s *Service) userByUsername(db *gorm.DB, username, condition string) (User, error) {
	where := func(q *gorm.DB) *gorm.DB {
		if condition != "" {
			q = q.Where(condition)
		}
		return q
	}
	var u User
	err := where(db.Where("username = ?", username)).First(&u).Error
	if err == nil || !errors.Is(err, gorm.ErrRecordNotFound) || !s.options.CaseInsensitiveUsernames {
		return u, err
	}
	var matches []User
	if err := where(db.Where("lower(trim(username)) = lower(trim(?))", username)).Limit(2).Find(&matches).Error; err != nil {
		return User{}, err
	}
	if len(matches) != 1 {
		return User{}, gorm.ErrRecordNotFound
	}
	return matches[0], nil
}

// PasswordBackend adapts the built-in password verifier to an ordered backend
// list. The service still applies its disabled-user check after this callback.
func (s *Service) PasswordBackend(ctx context.Context, username, password string) (int64, error) {
	copy := *s
	copy.options.Backend = nil
	copy.options.Backends = nil
	copy.options.AuthenticationMethods = nil
	u, err := copy.Authenticate(ctx, username, password)
	return u.ID, err
}
func digest(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
func token() string { return rand.Text() }
func (s *Service) Authenticate(ctx context.Context, username, password string) (User, error) {
	return s.AuthenticateCredentials(ctx, Credentials{Username: username, Password: password})
}

// AuthenticateCredentials is the single typed authentication entry point for
// password, verified OIDC identity, and application-defined methods.
func (s *Service) AuthenticateCredentials(ctx context.Context, credentials Credentials) (User, error) {
	// Fast path for the default password method: run password KDF outside any
	// PostgreSQL transaction so slow Argon2id/bcrypt work never holds a DB
	// connection idle-in-transaction.
	if len(s.options.AuthenticationMethods) == 0 && credentials.Identity == nil {
		return s.authenticatePassword(ctx, credentials.Username, credentials.Password)
	}
	var user User
	err := database.Atomic(ctx, s.options.DB, func(tx *gorm.DB) error {
		var e error
		user, e = s.authenticateTx(ctx, tx, credentials)
		return e
	})
	return user, err
}

// PasswordMethod and OIDCMethod let an application place the first-party
// methods anywhere in an explicit ordered method list.
func (s *Service) PasswordMethod() AuthenticationMethod {
	return AuthenticationMethod{Name: "password", Authenticate: func(ctx context.Context, tx *gorm.DB, c Credentials) (User, error) {
		if c.Identity != nil {
			return User{}, ErrCredentials
		}
		copy := *s
		copy.options.DB = tx
		return copy.authenticatePassword(ctx, c.Username, c.Password)
	}}
}

func (s *Service) OIDCMethod() AuthenticationMethod {
	return AuthenticationMethod{Name: "oidc", Authenticate: func(ctx context.Context, tx *gorm.DB, c Credentials) (User, error) {
		if c.Identity == nil {
			return User{}, ErrCredentials
		}
		if err := c.Identity.validate(); err != nil {
			return User{}, err
		}
		return s.resolveIdentity(ctx, tx, *c.Identity)
	}}
}

// WithAuthenticationMethods returns an independently configured service. Call
// it at application startup, before constructing browser or HTTP adapters.
func (s *Service) WithAuthenticationMethods(methods ...AuthenticationMethod) (*Service, error) {
	copy := *s
	copy.options.AuthenticationMethods = append([]AuthenticationMethod(nil), methods...)
	if err := copy.options.Validate(); err != nil {
		return nil, err
	}
	return &copy, nil
}

func (s *Service) authenticateTx(ctx context.Context, tx *gorm.DB, credentials Credentials) (User, error) {
	methods := s.options.AuthenticationMethods
	if len(methods) == 0 {
		methods = []AuthenticationMethod{s.PasswordMethod(), s.OIDCMethod()}
	}
	for _, method := range methods {
		var u User
		err := database.Atomic(ctx, tx, func(attempt *gorm.DB) error {
			var e error
			u, e = method.Authenticate(ctx, attempt, credentials)
			if e == nil && u.ID == 0 {
				return ErrCredentials
			}
			return e
		})
		if errors.Is(err, ErrCredentials) {
			continue
		}
		if err != nil {
			return User{}, err
		}
		if u.ID == 0 {
			continue
		}
		var current User
		if err := tx.First(&current, u.ID).Error; err != nil || !current.Active {
			return User{}, ErrCredentials
		}
		current.AuthBackend = u.AuthBackend
		if current.AuthBackend == "" {
			current.AuthBackend = method.Name
		}
		return current, nil
	}
	return User{}, ErrCredentials
}

func (s *Service) authenticatePassword(ctx context.Context, username, password string) (User, error) {
	var u User
	db := s.options.DB.WithContext(ctx)
	backends := s.options.Backends
	if len(backends) == 0 && s.options.Backend != nil {
		backends = []NamedBackend{{Name: "legacy", Authenticate: s.options.Backend}}
	}
	if len(backends) != 0 {
		found := false
		for _, backend := range backends {
			id, err := backend.Authenticate(ctx, username, password)
			if errors.Is(err, ErrCredentials) {
				continue
			}
			if err != nil {
				return User{}, err
			}
			if id <= 0 {
				continue
			}
			if err = db.First(&u, id).Error; err != nil {
				return User{}, ErrCredentials
			}
			u.AuthBackend = backend.Name
			found = true
			break
		}
		if !found {
			return User{}, ErrCredentials
		}
	} else {
		var err error
		u, err = s.userByUsername(db, username, "")
		hash := u.PasswordHash
		if err != nil || !u.HasUsablePassword() {
			hash = "" // Run the same verification pass with dummy hashes.
		}
		upgrade, err := s.verify(ctx, hash, password)
		if err != nil {
			return User{}, err
		}
		u.AuthBackend = "password"
		if upgrade {
			h, err := s.hashPassword(ctx, password)
			if err != nil {
				return User{}, err
			}
			result := db.Model(&User{}).Where("id = ? AND password_hash = ?", u.ID, u.PasswordHash).Update("password_hash", h)
			if result.Error != nil {
				return User{}, result.Error
			}
			if result.RowsAffected == 1 {
				u.PasswordHash = h
			} else {
				// Another login or a password change replaced the hash after
				// this one verified. Accept only if the stored hash still
				// verifies this password (a concurrent upgrade); a changed
				// password rejects it.
				var current User
				if err := db.First(&current, u.ID).Error; err != nil {
					return User{}, ErrCredentials
				}
				if _, err := s.verify(ctx, current.PasswordHash, password); err != nil {
					return User{}, err
				}
				current.AuthBackend = u.AuthBackend
				u = current
			}
		}
	}
	if !u.Active {
		return User{}, ErrCredentials
	}
	return u, nil
}

// Login authenticates and creates a session. It emits LoggedIn inside the
// session transaction, and LoginFailed when the credentials are rejected.
func (s *Service) Login(ctx context.Context, username, password string) (string, error) {
	raw, _, err := s.loginAndEmit(ctx, username, password)
	return raw, err
}

func (s *Service) loginAndEmit(ctx context.Context, username, password string) (string, int64, error) {
	raw, userID, err := s.login(ctx, username, password)
	if err != nil && errors.Is(err, ErrCredentials) {
		if e := LoginFailed.Emit(ctx, LoginFailure{Username: username}); e != nil {
			err = errors.Join(err, e)
		}
	}
	return raw, userID, err
}

func (s *Service) login(ctx context.Context, username, password string) (string, int64, error) {
	u, err := s.Authenticate(ctx, username, password)
	if err != nil {
		return "", 0, err
	}
	raw := token()
	err = database.Atomic(ctx, s.options.DB, func(tx *gorm.DB) error {
		var current User
		if e := tx.Raw(lockedSelect(tx, "SELECT * FROM accounts_users WHERE id=?"), u.ID).Scan(&current).Error; e != nil {
			return e
		}
		if !current.Active || current.PasswordHash != u.PasswordHash {
			return ErrCredentials
		}
		// A successful login supersedes outstanding recovery links. Hold the
		// user lock so a concurrent recovery request cannot race this decision.
		if e := tx.Exec("DELETE FROM accounts_recovery WHERE user_id=?", u.ID).Error; e != nil {
			return e
		}
		if e := tx.Exec("INSERT INTO accounts_sessions(token,user_id,expires,backend) VALUES(?,?,?,?)", digest(raw), u.ID, time.Now().Add(s.options.SessionLifetime), u.AuthBackend).Error; e != nil {
			return e
		}
		if e := tx.Model(&User{}).Where("id=?", u.ID).Update("last_login", time.Now().UTC()).Error; e != nil {
			return e
		}
		current.AuthBackend = u.AuthBackend
		return LoggedIn.Emit(ctx, Login{User: current, Backend: u.AuthBackend, Tx: tx})
	})
	if err != nil {
		return "", 0, err
	}
	return raw, u.ID, nil
}

func (s *Service) sessionTouchInterval() time.Duration {
	if s.options.IdleTimeout > 0 {
		d := s.options.IdleTimeout / 4
		if d > time.Minute {
			return time.Minute
		}
		if d <= 0 {
			return time.Nanosecond
		}
		return d
	}
	return time.Minute
}

func (s *Service) current(ctx context.Context, raw string) (User, bool, error) {
	var row struct {
		User
		Impersonated bool `gorm:"column:impersonated"`
		NeedsTouch   bool `gorm:"column:needs_touch"`
	}
	tokenHash := digest(raw)
	idleSecs := s.options.IdleTimeout.Seconds()
	touchSecs := s.sessionTouchInterval().Seconds()
	err := s.options.DB.WithContext(ctx).Raw(sessionSQL(s.options.DB, `SELECT u.*, s.backend AS auth_backend,
 (s.impersonation_id IS NOT NULL) AS impersonated,
 (s.last_seen < now() - (?::double precision * interval '1 second')) AS needs_touch
 FROM accounts_sessions s JOIN accounts_users u ON s.user_id=u.id
 WHERE s.token=? AND s.expires>now() AND u.active
 AND (?::double precision = 0 OR s.last_seen > now() - (?::double precision * interval '1 second'))
 AND (s.impersonation_id IS NULL OR EXISTS (SELECT 1 FROM accounts_impersonations i JOIN accounts_users a ON a.id=i.actor_id
  WHERE i.id=s.impersonation_id AND i.ended IS NULL AND a.active AND a.superuser))`),
		touchSecs, tokenHash, idleSecs, idleSecs).Scan(&row).Error
	if err != nil {
		return User{}, false, err
	}
	if row.ID == 0 {
		return User{}, false, ErrCredentials
	}
	if row.NeedsTouch {
		_ = s.options.DB.WithContext(ctx).Exec(sessionSQL(s.options.DB, `UPDATE accounts_sessions SET last_seen=now()
 WHERE token=? AND last_seen < now() - (?::double precision * interval '1 second')`), tokenHash, touchSecs).Error
	}
	return row.User, row.Impersonated, nil
}

func (s *Service) Current(ctx context.Context, raw string) (User, error) {
	u, _, err := s.current(ctx, raw)
	return u, err
}

// ownSession resolves raw like Current but refuses an impersonation session
// with ErrForbidden. Every service operation that creates a durable
// credential, changes the account's identity or manages its sessions from a
// session token resolves it here, so an impersonating superuser cannot act on
// the subject's credentials through any adapter.
func (s *Service) ownSession(ctx context.Context, raw string) (User, error) {
	u, impersonated, err := s.current(ctx, raw)
	if err != nil {
		return User{}, err
	}
	if impersonated {
		return User{}, ErrForbidden
	}
	return u, nil
}

func (s *Service) rotate(ctx context.Context, raw string) (string, User, error) {
	u, _, err := s.current(ctx, raw)
	if err != nil {
		return "", User{}, err
	}
	next := token()
	idleSecs := s.options.IdleTimeout.Seconds()
	result := s.options.DB.WithContext(ctx).Exec(sessionSQL(s.options.DB, `UPDATE accounts_sessions SET token=? WHERE token=? AND expires>now()
 AND (?::double precision = 0 OR last_seen > now() - (?::double precision * interval '1 second'))`), digest(next), digest(raw), idleSecs, idleSecs)
	if result.Error != nil {
		return "", User{}, result.Error
	}
	if result.RowsAffected != 1 {
		return "", User{}, ErrCredentials
	}
	return next, u, nil
}

// Rotate replaces a valid account token without extending its absolute
// lifetime. Use it when a signed-in user's privilege level changes.
func (s *Service) Rotate(ctx context.Context, raw string) (string, error) {
	next, _, err := s.rotate(ctx, raw)
	return next, err
}

// Logout deletes the session and emits LoggedOut inside the same
// transaction. An unknown or expired-and-cleaned token emits nothing.
func (s *Service) Logout(ctx context.Context, raw string) error {
	return database.Atomic(ctx, s.options.DB, func(tx *gorm.DB) error {
		// Logging out of an impersonation session ends the impersonation.
		if err := s.endImpersonations(ctx, tx, "id=(SELECT impersonation_id FROM accounts_sessions WHERE token=?)", digest(raw)); err != nil {
			return err
		}
		var userID int64
		if err := tx.Raw("DELETE FROM accounts_sessions WHERE token=? RETURNING user_id", digest(raw)).Scan(&userID).Error; err != nil {
			return err
		}
		if userID == 0 {
			return nil
		}
		return LoggedOut.Emit(ctx, Logout{UserID: userID, Tx: tx})
	})
}

// discard deletes a session created by a login that did not complete; it is
// not a logout and emits nothing.
func (s *Service) discard(ctx context.Context, raw string) error {
	return s.options.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return deleteSessions(tx, "token=?", digest(raw))
	})
}
func (s *Service) Revoke(ctx context.Context, id int64) error {
	return s.options.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var u User
		if err := tx.Raw(lockedSelect(tx, "SELECT * FROM accounts_users WHERE id=?"), id).Scan(&u).Error; err != nil {
			return err
		}
		return deleteSessions(tx, "user_id=?", id)
	})
}

// SessionInfo describes an active account token without exposing its bearer
// secret. ID is an opaque selector that can only revoke this user's session.
type SessionInfo struct {
	ID       string    `json:"id"`
	LastSeen time.Time `json:"last_seen"`
	Expires  time.Time `json:"expires"`
	Current  bool      `json:"current"`
}

// Sessions returns active sessions for a user, newest first. The optional raw
// token identifies the current session; callers must authenticate the user.
func (s *Service) Sessions(ctx context.Context, id int64, raw string) ([]SessionInfo, error) {
	var sessions []SessionInfo
	err := s.options.DB.WithContext(ctx).Raw(sessionSQL(s.options.DB, `SELECT token AS id, last_seen, expires FROM accounts_sessions
 WHERE user_id=? AND expires>now() AND (?::double precision=0 OR last_seen>now()-(?::double precision*interval '1 second'))
 ORDER BY last_seen DESC, token`), id, s.options.IdleTimeout.Seconds(), s.options.IdleTimeout.Seconds()).Scan(&sessions).Error
	if err != nil {
		return nil, err
	}
	for i := range sessions {
		sessions[i].Current = raw != "" && sessions[i].ID == digest(raw)
	}
	return sessions, nil
}

// RevokeSession removes one of the user's sessions. The user ID constraint
// prevents a selector learned elsewhere from affecting another account.
func (s *Service) RevokeSession(ctx context.Context, id int64, sessionID string) error {
	if len(sessionID) != 64 {
		return ErrCredentials
	}
	for _, c := range sessionID {
		if !strings.ContainsRune("0123456789abcdef", c) {
			return ErrCredentials
		}
	}
	return s.options.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return deleteSessions(tx, "user_id=? AND token=?", id, sessionID)
	})
}

// ChangePasswordKeepingSession changes the password and revokes every other
// session. It retains the current account token so the browser can stay signed
// in; password KDF work runs outside the DB transaction before locking the user.
func (s *Service) ChangePasswordKeepingSession(ctx context.Context, raw, old, password string) error {
	u, err := s.ownSession(ctx, raw)
	if err != nil {
		return err
	}
	if _, err := s.verify(ctx, u.PasswordHash, old); err != nil {
		return err
	}
	h, err := s.hashForUser(ctx, password, u)
	if err != nil {
		return err
	}
	tokenHash := digest(raw)
	idleSecs := s.options.IdleTimeout.Seconds()
	return database.Atomic(ctx, s.options.DB, func(tx *gorm.DB) error {
		var current User
		if err := tx.Raw(sessionSQL(s.options.DB, `SELECT u.* FROM accounts_users u JOIN accounts_sessions s ON s.user_id=u.id
 WHERE s.token=? AND s.expires>now() AND u.active
 AND (?::double precision=0 OR s.last_seen>now()-(?::double precision*interval '1 second'))
 FOR UPDATE OF u`), tokenHash, idleSecs, idleSecs).Scan(&current).Error; err != nil {
			return err
		}
		if current.ID == 0 || current.PasswordHash != u.PasswordHash {
			return ErrCredentials
		}
		if current.Username != u.Username || current.Email != u.Email || current.FirstName != u.FirstName || current.LastName != u.LastName {
			if err := s.validatePassword(ctx, password, current); err != nil {
				return err
			}
		}
		if err := tx.Model(&User{}).Where("id=?", current.ID).Update("password_hash", h).Error; err != nil {
			return err
		}
		if err := deleteSessions(tx, "user_id=? AND token<>?", current.ID, tokenHash); err != nil {
			return err
		}
		if err := tx.Exec("DELETE FROM accounts_recovery WHERE user_id=?", current.ID).Error; err != nil {
			return err
		}
		return PasswordChanged.Emit(ctx, PasswordChange{UserID: current.ID, Tx: tx})
	})
}
func replacePassword(db *gorm.DB, id int64, h string) error {
	if err := db.Model(&User{}).Where("id=?", id).Update("password_hash", h).Error; err != nil {
		return err
	}
	if err := deleteSessions(db, "user_id=?", id); err != nil {
		return err
	}
	return db.Exec("DELETE FROM accounts_recovery WHERE user_id=?", id).Error
}
func (s *Service) ChangePassword(ctx context.Context, id int64, old, password string) error {
	var u User
	if err := s.options.DB.WithContext(ctx).Raw("SELECT * FROM accounts_users WHERE id=?", id).Scan(&u).Error; err != nil {
		return err
	}
	if _, err := s.verify(ctx, u.PasswordHash, old); err != nil {
		return err
	}
	if u.ID == 0 || !u.Active {
		return ErrCredentials
	}
	h, err := s.hashForUser(ctx, password, u)
	if err != nil {
		return err
	}
	return database.Atomic(ctx, s.options.DB, func(tx *gorm.DB) error {
		var current User
		if err := tx.Raw(lockedSelect(tx, "SELECT * FROM accounts_users WHERE id=?"), id).Scan(&current).Error; err != nil {
			return err
		}
		if current.ID == 0 || !current.Active || current.PasswordHash != u.PasswordHash {
			return ErrCredentials
		}
		if current.Username != u.Username || current.Email != u.Email || current.FirstName != u.FirstName || current.LastName != u.LastName {
			if err := s.validatePassword(ctx, password, current); err != nil {
				return err
			}
		}
		if err := replacePassword(tx, id, h); err != nil {
			return err
		}
		return PasswordChanged.Emit(ctx, PasswordChange{UserID: id, Tx: tx})
	})
}

// RequestRecovery returns success for unknown/disabled users. Delivery is injected;
// callers should rate limit requests and avoid exposing delivery errors publicly.
func (s *Service) RequestRecovery(ctx context.Context, username string) error {
	if s.options.DeliverRecovery == nil {
		return errors.New("recovery delivery is not configured")
	}
	u, err := s.userByUsername(s.options.DB.WithContext(ctx), username, "active")
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	raw := token()
	if s.options.RecoverySigner != nil {
		var signingErr error
		raw, signingErr = s.options.RecoverySigner.Sign([]byte(raw))
		if signingErr != nil {
			return signingErr
		}
	}
	err = s.options.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var current User
		if e := tx.Raw(lockedSelect(tx, "SELECT * FROM accounts_users WHERE id=?"), u.ID).Scan(&current).Error; e != nil {
			return e
		}
		if !current.Active || current.PasswordHash != u.PasswordHash {
			return ErrCredentials
		}
		return tx.Exec("INSERT INTO accounts_recovery(token,user_id,expires) VALUES(?,?,?)", digest(raw), u.ID, time.Now().Add(s.options.RecoveryLifetime)).Error
	})
	if err != nil {
		return err
	}
	if err = s.options.DeliverRecovery(ctx, u, raw); err != nil {
		cleanup := s.options.DB.WithContext(ctx).Exec("DELETE FROM accounts_recovery WHERE token=?", digest(raw)).Error
		return errors.Join(err, cleanup)
	}
	return nil
}
func (s *Service) ResetPassword(ctx context.Context, raw, password string) error {
	if s.options.RecoverySigner != nil {
		if _, err := s.options.RecoverySigner.Verify(raw, s.options.RecoveryLifetime); err != nil {
			return ErrCredentials
		}
	}
	tokenHash := digest(raw)
	var u User
	if err := s.options.DB.WithContext(ctx).Raw("SELECT u.* FROM accounts_users u JOIN accounts_recovery r ON r.user_id=u.id WHERE r.token=? AND r.expires>CURRENT_TIMESTAMP AND u.active", tokenHash).Scan(&u).Error; err != nil {
		return err
	}
	if u.ID == 0 {
		return ErrCredentials
	}
	h, err := s.hashForUser(ctx, password, u)
	if err != nil {
		return err
	}
	return database.Atomic(ctx, s.options.DB, func(tx *gorm.DB) error {
		var current User
		if err := tx.Raw(sessionSQL(tx, "SELECT u.* FROM accounts_users u JOIN accounts_recovery r ON r.user_id=u.id WHERE r.token=? AND r.expires>CURRENT_TIMESTAMP AND u.active FOR UPDATE OF u"), tokenHash).Scan(&current).Error; err != nil {
			return err
		}
		if current.ID == 0 {
			return ErrCredentials
		}
		if current.Username != u.Username || current.Email != u.Email || current.FirstName != u.FirstName || current.LastName != u.LastName {
			if err := s.validatePassword(ctx, password, current); err != nil {
				return err
			}
		}
		result := tx.Exec("DELETE FROM accounts_recovery WHERE token=? AND expires>CURRENT_TIMESTAMP", tokenHash)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrCredentials
		}
		if err := replacePassword(tx, current.ID, h); err != nil {
			return err
		}
		// A reset is the recovery path after a compromise: tokens minted by
		// whoever held the account must stop working. A password change by
		// the signed-in user keeps the user's integrations.
		if err := revokeAPITokens(tx, current.ID); err != nil {
			return err
		}
		change := PasswordChange{UserID: current.ID, Reset: true, Tx: tx}
		if err := PasswordChanged.Emit(ctx, change); err != nil {
			return err
		}
		return PasswordReset.Emit(ctx, change)
	})
}

// HasPermission checks model/action permission strings. Object authorization is
// an explicit application policy and must additionally constrain object access.
func (s *Service) HasPermission(ctx context.Context, id int64, permission string) (bool, error) {
	return (User{ID: id}).HasPerm(ctx, s, permission)
}
func (s *Service) Cleanup(ctx context.Context) error {
	// Expired and idle sessions go, and every impersonation whose session is
	// gone (however it was removed) gets its end time in the audit trail.
	// Every step runs even if an earlier one fails, so one problem never
	// stops the rest of the cleanup; failures are reported together.
	var errs []error
	if err := s.options.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := deleteSessions(tx, `expires<=now()
 OR (?::double precision > 0 AND last_seen <= now() - (?::double precision * interval '1 second'))`, s.options.IdleTimeout.Seconds(), s.options.IdleTimeout.Seconds()); err != nil {
			return err
		}
		return endOrphanedImpersonations(tx)
	}); err != nil {
		errs = append(errs, err)
	}
	for _, statement := range []string{
		"DELETE FROM accounts_recovery WHERE expires<=CURRENT_TIMESTAMP",
		"DELETE FROM accounts_verifications WHERE expires<=CURRENT_TIMESTAMP",
		"DELETE FROM accounts_api_tokens WHERE expires_at<=CURRENT_TIMESTAMP",
	} {
		if err := s.options.DB.WithContext(ctx).Exec(statement).Error; err != nil {
			errs = append(errs, err)
		}
	}
	// An expired registration that was never verified releases its address.
	// Each is deleted on its own: an application row that still references
	// one (through a Registered subscriber) keeps that row, not the others.
	var expired []int64
	if err := s.options.DB.WithContext(ctx).Raw("SELECT id FROM accounts_users WHERE registration_expires<=CURRENT_TIMESTAMP AND NOT active AND NOT email_verified ORDER BY id").Scan(&expired).Error; err != nil {
		errs = append(errs, err)
	}
	var kept []int64
	for _, id := range expired {
		err := s.options.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			return tx.Exec("DELETE FROM accounts_users WHERE id=? AND registration_expires<=CURRENT_TIMESTAMP AND NOT active AND NOT email_verified", id).Error
		})
		if err != nil {
			kept = append(kept, id)
		}
	}
	if len(kept) > 0 {
		errs = append(errs, fmt.Errorf("accounts cleanup: %d expired registrations (user IDs %v) are still referenced by application rows; delete those rows first", len(kept), kept))
	}
	return errors.Join(errs...)
}

// SetActive changes availability. Disabling also revokes sessions, recovery
// and verification links and API tokens, so re-enabling the account cannot
// revive old credentials: the user signs in again and creates new tokens.
func (s *Service) SetActive(ctx context.Context, id int64, active bool) error {
	return database.Atomic(ctx, s.options.DB, func(tx *gorm.DB) error {
		result := tx.Model(&User{}).Where("id=?", id).Update("active", active)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
		if !active {
			return s.revokeInactiveTx(ctx, tx, id)
		}
		return nil
	})
}

func (s *Service) revokeInactiveTx(ctx context.Context, tx *gorm.DB, ids ...int64) error {
	if err := endInactiveImpersonations(ctx, tx, ids); err != nil {
		return err
	}
	// Verification links go too: an administrator's disable must not be undone
	// by the owner verifying or resending a registration, so the account also
	// stops being a pending registration that Cleanup would release.
	if err := deleteSessions(tx, "user_id IN ?", ids); err != nil {
		return err
	}
	for _, table := range []string{"accounts_recovery", "accounts_verifications"} {
		if err := tx.Exec("DELETE FROM "+table+" WHERE user_id IN ?", ids).Error; err != nil {
			return err
		}
	}
	if err := revokeAPITokens(tx, ids...); err != nil {
		return err
	}
	return tx.Exec("UPDATE accounts_users SET registration_expires=NULL WHERE id IN ?", ids).Error
}

// revokeAPITokens permanently revokes live API tokens for the selected users.
// Re-enabling an account never restores a revoked token.
func revokeAPITokens(tx *gorm.DB, ids ...int64) error {
	return tx.Exec("UPDATE accounts_api_tokens SET revoked_at=CURRENT_TIMESTAMP WHERE user_id IN ? AND revoked_at IS NULL", ids).Error
}

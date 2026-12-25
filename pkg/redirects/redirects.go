// Package redirects provides PostgreSQL-backed HTTP redirect management with
// optional caching, 404 fallback middleware, and admin integration.
package redirects

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"runtime/debug"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/cache"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/response"
	"golang.org/x/mod/semver"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

//go:embed all:migrations
var migrations embed.FS

const (
	modulePath = "github.com/cicadalabsmv/cicadel"

	// DefaultCacheTTL is used when Options.Cache is set and Options.CacheTTL is 0.
	DefaultCacheTTL = 5 * time.Minute
)

// ErrInvalidRedirect marks a redirect that fails validation.
var ErrInvalidRedirect = errors.New("redirects: invalid redirect")

// Redirect is a database-managed redirect or 410 Gone rule.
type Redirect struct {
	ID         int64     `gorm:"primaryKey"`
	OldPath    string    `gorm:"not null;uniqueIndex:redirects_old_path_key;index:redirects_active_old_path,priority:2"`
	NewPath    string    `gorm:"not null"`
	StatusCode int       `gorm:"size:16;not null;default:301"`
	Active     bool      `gorm:"not null;default:true;index:redirects_active_old_path,priority:1"`
	CreatedAt  time.Time `gorm:"not null;default:now()"`
	UpdatedAt  time.Time `gorm:"not null;default:now()"`
}

// TableName returns the PostgreSQL table name for Redirect.
func (Redirect) TableName() string { return "redirects_redirects" }

// Options configure a redirects Service.
type Options struct {
	// Cache enables caching in Resolve. Only positive hits use the shared backend.
	Cache *cache.Client
	// CacheTTL enables local caching even without Cache. Zero defaults to
	// DefaultCacheTTL with Cache and leaves reads uncached otherwise.
	CacheTTL time.Duration
	// AllowedHosts permits absolute http/https redirect targets whose host
	// matches one of these entries (host or host:port). Empty allows only local
	// absolute paths validated by response.LocalPath.
	AllowedHosts []string
	// PreserveQuery copies the incoming request query string onto redirect
	// targets that do not already define a query string.
	PreserveQuery bool
}

// Service manages stored redirects, resolves incoming paths, and exposes 404
// fallback middleware.
type Service struct {
	db            *gorm.DB
	lookups       *lookupState
	direct        bool
	cache         *cache.Client
	cacheTTL      time.Duration
	allowedHosts  map[string]struct{}
	preserveQuery bool
}

// Descriptor returns the installable Cicadel app descriptor for redirects,
// carrying its manifest and embedded PostgreSQL migrations.
func Descriptor() cicadel.App {
	m, _ := fs.Sub(migrations, "migrations")
	return cicadel.App{
		Name: "redirects",
		Manifest: &cicadel.Manifest{
			Module:    modulePath,
			Version:   moduleVersion(),
			API:       cicadel.AppAPIVersion,
			Providers: []string{"postgres"},
		},
		Migrations: m,
	}
}

// App returns the installable Cicadel app for s.
func (s *Service) App() cicadel.App {
	return Descriptor()
}

// New validates db and opts and constructs a Service.
func New(db *gorm.DB, opts Options) (*Service, error) {
	if db == nil {
		return nil, errors.New("redirects: database is required")
	}
	if db.Dialector != nil && db.Dialector.Name() != "postgres" {
		return nil, fmt.Errorf("redirects: PostgreSQL is required, got %q", db.Dialector.Name())
	}
	ttl := opts.CacheTTL
	if ttl == 0 && opts.Cache != nil {
		ttl = DefaultCacheTTL
	}
	if ttl < 0 {
		return nil, errors.New("redirects: CacheTTL must not be negative")
	}
	allowed := make(map[string]struct{}, len(opts.AllowedHosts))
	for _, host := range opts.AllowedHosts {
		normalized, err := normalizeAllowedHost(host)
		if err != nil {
			return nil, err
		}
		allowed[normalized] = struct{}{}
	}
	var transaction bool
	if db.Statement != nil {
		_, transaction = db.Statement.ConnPool.(gorm.TxCommitter)
	}
	return &Service{
		direct:        transaction,
		db:            db,
		lookups:       &lookupState{},
		cache:         opts.Cache,
		cacheTTL:      ttl,
		allowedHosts:  allowed,
		preserveQuery: opts.PreserveQuery,
	}, nil
}

// WithDB returns a shallow copy of s bound to db (for example, a transaction
// *gorm.DB from database.Atomic). A different handle reads directly to avoid
// sharing uncommitted or scoped results. Writes still invalidate s on commit.
func (s *Service) WithDB(db *gorm.DB) *Service {
	cp := *s
	if db != nil && db != s.db {
		cp.db = db
		cp.direct = true
	}
	return &cp
}

func normalizeAllowedHost(raw string) (string, error) {
	if raw == "" || !utf8.ValidString(raw) || strings.Contains(raw, "*") {
		return "", fmt.Errorf("redirects: invalid allowed host %q", raw)
	}
	for _, r := range raw {
		if r <= ' ' || r == 0x7f || r == '\\' || r == '/' || r == '?' || r == '#' || r == '@' {
			return "", fmt.Errorf("redirects: invalid allowed host %q", raw)
		}
	}
	u, err := url.Parse("https://" + raw)
	if err != nil || u.Host == "" || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("redirects: invalid allowed host %q", raw)
	}
	if !strings.EqualFold(u.Host, raw) {
		return "", fmt.Errorf("redirects: invalid allowed host %q", raw)
	}
	return strings.ToLower(u.Host), nil
}

// ValidStatusCode reports whether code is one of the supported redirect or gone
// status codes (301, 302, 307, 308, 410).
func ValidStatusCode(code int) bool {
	switch code {
	case http.StatusMovedPermanently,
		http.StatusFound,
		http.StatusTemporaryRedirect,
		http.StatusPermanentRedirect,
		http.StatusGone:
		return true
	default:
		return false
	}
}

// Validate checks r against all path, status-code, loop, and host rules.
func (s *Service) Validate(r Redirect) error {
	if msg := validateOldPath(r.OldPath); msg != "" {
		return fmt.Errorf("%w: %s", ErrInvalidRedirect, msg)
	}
	if !ValidStatusCode(r.StatusCode) {
		return fmt.Errorf("%w: status code %d must be 301, 302, 307, 308, or 410", ErrInvalidRedirect, r.StatusCode)
	}
	if msg := s.validateNewPath(r.OldPath, r.NewPath, r.StatusCode); msg != "" {
		return fmt.Errorf("%w: %s", ErrInvalidRedirect, msg)
	}
	return nil
}

func validateOldPath(oldPath string) string {
	if !utf8.ValidString(oldPath) || !response.LocalPath(oldPath) {
		return "old_path must be a local absolute path"
	}
	if strings.ContainsAny(oldPath, "?#") {
		return "old_path must not contain a query string or fragment"
	}
	return ""
}

func (s *Service) validateNewPath(oldPath, newPath string, statusCode int) string {
	if statusCode == http.StatusGone {
		if newPath != "" {
			return "new_path must be empty for 410 Gone"
		}
		return ""
	}
	if newPath == "" {
		return "new_path is required for 3xx redirects"
	}
	if !utf8.ValidString(newPath) {
		return "new_path must be valid UTF-8"
	}
	if newPath == oldPath {
		return "new_path must differ from old_path"
	}
	if response.LocalPath(newPath) {
		path, _, _ := strings.Cut(newPath, "?")
		path, _, _ = strings.Cut(path, "#")
		// LocalPath already checked URL syntax. Compare the decoded path
		// without parsing the whole target a second time.
		if decoded, err := url.PathUnescape(path); err == nil && decoded == oldPath {
			return "new_path must not redirect to old_path"
		}
		return ""
	}
	if len(s.allowedHosts) == 0 {
		return "new_path must be a local absolute path"
	}
	if !s.validCrossHostURL(newPath) {
		return "new_path must be a local absolute path or an http/https URL on an allowed host"
	}
	return ""
}

func (s *Service) validCrossHostURL(target string) bool {
	for _, c := range target {
		if c == '\\' || unicode.IsSpace(c) || unicode.IsControl(c) {
			return false
		}
	}
	u, err := url.Parse(target)
	if err != nil {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "http" && scheme != "https") || u.Opaque != "" || u.User != nil || u.Host == "" || u.Hostname() == "" {
		return false
	}
	_, ok := s.allowedHosts[strings.ToLower(u.Host)]
	return ok
}

// Create validates and inserts a new redirect, invalidating any cached entry
// for its OldPath on transaction commit.
func (s *Service) Create(ctx context.Context, r Redirect) (*Redirect, error) {
	if err := s.Validate(r); err != nil {
		return nil, err
	}
	var created Redirect
	err := database.Atomic(ctx, s.db, func(tx *gorm.DB) error {
		now := time.Now().UTC()
		created = Redirect{
			OldPath:    r.OldPath,
			NewPath:    r.NewPath,
			StatusCode: r.StatusCode,
			Active:     r.Active,
			CreatedAt:  now,
			UpdatedAt:  now,
		}
		if err := tx.Create(&created).Error; err != nil {
			return err
		}
		// GORM omits zero-value bool fields with a default:true tag on Create.
		if !r.Active && created.Active {
			if err := tx.Model(&created).Update("active", false).Error; err != nil {
				return err
			}
			created.Active = false
		}
		return s.invalidateOnCommit(ctx, tx, created.OldPath)
	})
	if err != nil {
		return nil, err
	}
	return &created, nil
}

// Update validates and updates an existing redirect identified by r.ID,
// invalidating cached entries for both its previous and updated OldPath on
// transaction commit.
func (s *Service) Update(ctx context.Context, r Redirect) (*Redirect, error) {
	if r.ID <= 0 {
		return nil, gorm.ErrRecordNotFound
	}
	if err := s.Validate(r); err != nil {
		return nil, err
	}
	var updated Redirect
	err := database.Atomic(ctx, s.db, func(tx *gorm.DB) error {
		var existing Redirect
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&existing, r.ID).Error; err != nil {
			return err
		}
		prevOldPath := existing.OldPath
		existing.OldPath = r.OldPath
		existing.NewPath = r.NewPath
		existing.StatusCode = r.StatusCode
		existing.Active = r.Active
		existing.UpdatedAt = time.Now().UTC()
		if err := tx.Model(&existing).Select("OldPath", "NewPath", "StatusCode", "Active", "UpdatedAt").Updates(&existing).Error; err != nil {
			return err
		}
		updated = existing
		return s.invalidateOnCommit(ctx, tx, prevOldPath, existing.OldPath)
	})
	if err != nil {
		return nil, err
	}
	return &updated, nil
}

// Delete removes the redirect with id and invalidates its cached OldPath on
// transaction commit.
func (s *Service) Delete(ctx context.Context, id int64) error {
	if id <= 0 {
		return gorm.ErrRecordNotFound
	}
	return database.Atomic(ctx, s.db, func(tx *gorm.DB) error {
		var existing Redirect
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&existing, id).Error; err != nil {
			return err
		}
		if err := tx.Delete(&existing).Error; err != nil {
			return err
		}
		return s.invalidateOnCommit(ctx, tx, existing.OldPath)
	})
}

// Get fetches a redirect by primary key ID.
func (s *Service) Get(ctx context.Context, id int64) (*Redirect, error) {
	if id <= 0 {
		return nil, gorm.ErrRecordNotFound
	}
	var row Redirect
	if err := s.db.WithContext(ctx).First(&row, id).Error; err != nil {
		return nil, err
	}
	return &row, nil
}

// List returns all redirects ordered by ID ascending.
func (s *Service) List(ctx context.Context) ([]Redirect, error) {
	var rows []Redirect
	if err := s.db.WithContext(ctx).Order("id ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

func (s *Service) invalidateOnCommit(ctx context.Context, tx *gorm.DB, oldPaths ...string) error {
	invalidate := func(hookCtx context.Context) error {
		return s.invalidate(hookCtx, oldPaths)
	}
	err := database.OnCommit(tx, invalidate)
	if errors.Is(err, database.ErrNoTransaction) {
		if invErr := invalidate(ctx); invErr != nil {
			slog.WarnContext(ctx, "redirects: cache invalidation failed", "error", invErr)
		}
		return nil
	}
	return err
}

func moduleVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "v0.0.0"
	}
	if info.Main.Path == modulePath && semver.IsValid(info.Main.Version) {
		return info.Main.Version
	}
	for _, dep := range info.Deps {
		if dep.Path == modulePath && semver.IsValid(dep.Version) {
			return dep.Version
		}
	}
	return "v0.0.0"
}

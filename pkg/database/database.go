// Package database integrates PostgreSQL and SQLite with GORM without hiding GORM APIs.
package database

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// tls12CipherSuites restricts explicit TLS 1.2 escape-hatch connections to
// 256-bit AEAD suites, excluding AES-128.
var tls12CipherSuites = []uint16{
	tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,
	tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,
	tls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256,
	tls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256,
}

// Open uses a single SQLite connection for sqlite://, file: and :memory:.
// Otherwise it connects to PostgreSQL with Cicadel's TLS 1.3 hardening and returns a
// GORM handle sharing one pgxpool with Pool and Query. Use Close after all
// queries finish. The SQL adapter keeps no idle connections. When TLS is enabled in
// DatabaseURL, connections default to TLS 1.3 (Go's hybrid ML-KEM key exchange
// with classical TLS 1.3 fallback). Operators needing a legacy TLS 1.2 server
// may pass sslminprotocolversion=TLSv1.2 in DatabaseURL, which restricts TLS
// 1.2 to 256-bit AEAD cipher suites.
//
// settings.Defaults allows 25 open and 25 idle connections per pool, with
// a 5-minute idle timeout and a 30-minute lifetime. SkipDefaultTransaction
// defaults to true, so standalone writes omit BEGIN and COMMIT. Use Atomic
// for multi-statement work, including hooks and association writes, or set
// SkipDefaultTransaction to false to restore GORM's implicit transactions.
//
// Keep GORM PrepareStmt false. pgx/v5 already caches prepared statements per
// connection. GORM's additional shared cache introduces lock contention and
// extra work to bind statements to transactions.
func Open(ctx context.Context, s settings.Settings) (*gorm.DB, error) {
	return openDB(ctx, s, false)
}

// OpenReadOnly opens a read-only database connection pool with SQLite and
// PostgreSQL parity.
//
// On SQLite, connections are opened with PRAGMA query_only = ON baked into the
// connector DSN (without mutating journal_mode on existing files).
// On PostgreSQL, every pooled connection sets
// default_transaction_read_only=on at startup so writes fail at the protocol
// level with ErrReadOnly.
func OpenReadOnly(ctx context.Context, s settings.Settings) (*gorm.DB, error) {
	return openDB(ctx, s, true)
}

type postgresDialect struct{ *postgres.Dialector }

func (d postgresDialect) Translate(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr != nil && pgErr.Code == "25006" {
		return &Error{Kind: ErrReadOnly, Code: "25006", Cause: err}
	}
	return d.Dialector.Translate(err)
}

func openDB(ctx context.Context, s settings.Settings, readOnly bool) (*gorm.DB, error) {
	if strings.TrimSpace(s.DatabaseURL) == "" {
		return nil, fmt.Errorf("DATABASE_URL is required")
	}
	if settings.IsSQLiteURL(s.DatabaseURL) {
		return openSQLite(ctx, s, readOnly)
	}
	shared, err := openPool(ctx, s, readOnly)
	if err != nil {
		return nil, err
	}
	sqlDB := shared.sql
	db, err := gorm.Open(postgresDialect{&postgres.Dialector{Config: &postgres.Config{Conn: sqlDB}}}, &gorm.Config{
		TranslateError:         true,
		Logger:                 logger.Default.LogMode(logger.Silent),
		DisableAutomaticPing:   true,
		SkipDefaultTransaction: s.SkipDefaultTransaction,
	})
	if err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("database initialization failed")
	}
	if err := db.Use(shared); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}
	if err = sqlDB.PingContext(ctx); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("database connection failed; check DATABASE_URL and server availability")
	}
	return db, nil
}

// Offline returns a dry-run PostgreSQL *gorm.DB handle that parses GORM model
// schemas without opening any network connection. Use it in offline commands
// (such as OpenAPI document generation) when wiring views.Resource bridges
// without a live PostgreSQL database.
func Offline() (*gorm.DB, error) {
	return gorm.Open(
		postgres.New(postgres.Config{
			DSN:                  "host=localhost user=unused dbname=unused",
			PreferSimpleProtocol: true,
		}),
		&gorm.Config{
			DisableAutomaticPing: true,
			DryRun:               true,
			Logger:               logger.Default.LogMode(logger.Silent),
		},
	)
}

// ParseConfig parses a PostgreSQL URL or keyword=value DSN, strips libpq TLS
// protocol bounds from startup RuntimeParams, and hardens every active
// tls.Config (primary and Fallbacks) to require TLS 1.3 by default. Returned
// errors never echo credentials from databaseURL.
func ParseConfig(databaseURL string) (*pgx.ConnConfig, error) {
	trimmed, err := validatePostgresDSN(databaseURL)
	if err != nil {
		return nil, err
	}
	cfg, err := pgx.ParseConfig(trimmed)
	if err != nil {
		// Never wrap pgx's parse error verbatim, as malformed DSNs may echo
		// substrings near userinfo or password fields.
		return nil, fmt.Errorf("%w: check DATABASE_URL syntax", ErrInvalidDatabaseURL)
	}
	if err := hardenConnConfig(cfg); err != nil {
		return nil, err
	}
	return cfg, nil
}

// ParsePoolConfig parses a PostgreSQL DSN for pgxpool, preserving pool_*
// options while applying Cicadel's TLS 1.3 hardening and credential-safe error
// handling.
func ParsePoolConfig(databaseURL string) (*pgxpool.Config, error) {
	trimmed, err := validatePostgresDSN(databaseURL)
	if err != nil {
		return nil, err
	}
	cfg, err := pgxpool.ParseConfig(trimmed)
	if err != nil {
		return nil, fmt.Errorf("%w: check DATABASE_URL syntax", ErrInvalidDatabaseURL)
	}
	if err := hardenConnConfig(cfg.ConnConfig); err != nil {
		return nil, err
	}
	return cfg, nil
}

func validatePostgresDSN(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("%w: DATABASE_URL is empty", ErrInvalidDatabaseURL)
	}
	if strings.ContainsRune(trimmed, 0) {
		return "", fmt.Errorf("%w: connection string contains NUL byte", ErrInvalidDatabaseURL)
	}
	if idx := strings.Index(trimmed, "://"); idx > 0 && isURLScheme(trimmed[:idx]) {
		scheme := strings.ToLower(trimmed[:idx])
		if scheme != "postgres" && scheme != "postgresql" {
			return "", fmt.Errorf("%w: scheme %q is not supported", ErrUnsupportedProvider, scheme)
		}
	} else if strings.HasPrefix(strings.ToLower(trimmed), "file:") {
		return "", fmt.Errorf("%w: file DSNs are not supported", ErrUnsupportedProvider)
	}
	return trimmed, nil
}

func isURLScheme(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isAlpha := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		isDigit := c >= '0' && c <= '9'
		if i == 0 {
			if !isAlpha {
				return false
			}
			continue
		}
		if !isAlpha && !isDigit && c != '+' && c != '-' && c != '.' {
			return false
		}
	}
	return true
}

func hardenConnConfig(cfg *pgx.ConnConfig) error {
	if cfg == nil {
		return nil
	}
	rawMin, _ := popRuntimeParam(cfg.RuntimeParams, "sslminprotocolversion")
	rawMax, _ := popRuntimeParam(cfg.RuntimeParams, "sslmaxprotocolversion")

	minVer, err := parseTLSProtocolVersion(rawMin, "sslminprotocolversion")
	if err != nil {
		return err
	}
	maxVer, err := parseTLSProtocolVersion(rawMax, "sslmaxprotocolversion")
	if err != nil {
		return err
	}
	if minVer == 0 {
		minVer = tls.VersionTLS13
	}
	if maxVer != 0 && minVer > maxVer {
		return fmt.Errorf("%w: sslminprotocolversion cannot exceed sslmaxprotocolversion", ErrInvalidDatabaseURL)
	}

	hardenTLSConfig(cfg.TLSConfig, minVer, maxVer)
	for _, fb := range cfg.Fallbacks {
		if fb != nil {
			hardenTLSConfig(fb.TLSConfig, minVer, maxVer)
		}
	}
	return nil
}

func hardenTLSConfig(tlsCfg *tls.Config, minVer, maxVer uint16) {
	if tlsCfg == nil {
		return
	}
	tlsCfg.MinVersion = minVer
	if maxVer != 0 {
		tlsCfg.MaxVersion = maxVer
	}
	if minVer == tls.VersionTLS12 {
		tlsCfg.CipherSuites = append([]uint16(nil), tls12CipherSuites...)
	}
}

func popRuntimeParam(params map[string]string, name string) (string, bool) {
	if len(params) == 0 {
		return "", false
	}
	if v, ok := params[name]; ok {
		delete(params, name)
		for k := range params {
			if strings.EqualFold(k, name) {
				delete(params, k)
			}
		}
		return v, true
	}
	var matches []string
	for k := range params {
		if strings.EqualFold(k, name) {
			matches = append(matches, k)
		}
	}
	if len(matches) == 0 {
		return "", false
	}
	sort.Strings(matches)
	val := params[matches[0]]
	for _, k := range matches {
		delete(params, k)
	}
	return val, true
}

func parseTLSProtocolVersion(raw, param string) (uint16, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return 0, nil
	}
	switch {
	case strings.EqualFold(v, "TLSv1.3"):
		return tls.VersionTLS13, nil
	case strings.EqualFold(v, "TLSv1.2"):
		return tls.VersionTLS12, nil
	default:
		return 0, fmt.Errorf("%w: invalid %s; supported values are TLSv1.3 and TLSv1.2", ErrInvalidDatabaseURL, param)
	}
}

func canonicalTLSProtocolVersion(raw string) string {
	switch v := strings.TrimSpace(raw); {
	case strings.EqualFold(v, "TLSv1.3"):
		return "TLSv1.3"
	case strings.EqualFold(v, "TLSv1.2"):
		return "TLSv1.2"
	default:
		return v
	}
}

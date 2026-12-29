package database

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/cicadalabsmv/cicadel/pkg/fields"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	modern "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// Dialect identifies a GORM backend, including inside an Atomic callback.
func Dialect(db *gorm.DB) string {
	if db == nil || db.Config == nil || db.Dialector == nil {
		return ""
	}
	return db.Dialector.Name()
}

func sqliteDSN(raw string, readOnly bool) (string, error) {
	path, query, _ := strings.Cut(strings.TrimPrefix(raw, "sqlite://"), "?")
	path = strings.TrimPrefix(path, "file:")
	if path == "" || strings.ContainsAny(raw, "\x00#") {
		return "", ErrInvalidDatabaseURL
	}
	options, err := url.ParseQuery(query)
	if err != nil {
		return "", ErrInvalidDatabaseURL
	}
	// Do not allow driver options to override the connection policy.
	for k, vs := range options {
		validMode := k == "mode" && (vs[0] == "memory" || vs[0] == "rwc" || vs[0] == "rw" || (readOnly && vs[0] == "ro"))
		validCache := k == "cache" && (vs[0] == "private" || vs[0] == "shared")
		if len(vs) != 1 || !(validMode || validCache) {
			return "", ErrInvalidDatabaseURL
		}
	}
	if path == "/:memory:" {
		path = ":memory:"
	}
	options.Set("_time_format", "sqlite")
	options.Set("_timezone", "UTC")
	if readOnly {
		options.Set("_txlock", "deferred")
	} else {
		options.Set("_txlock", "immediate")
	}
	options.Add("_pragma", "foreign_keys(ON)")
	options.Add("_pragma", "busy_timeout(5000)")
	if readOnly {
		options.Add("_pragma", "query_only(ON)")
	} else if path != ":memory:" && options.Get("mode") != "memory" {
		options.Add("_pragma", "journal_mode(WAL)")
	}
	return "file:" + path + "?" + options.Encode(), nil
}

func openSQLite(ctx context.Context, s settings.Settings, readOnly bool) (*gorm.DB, error) {
	dsn, err := sqliteDSN(strings.TrimSpace(s.DatabaseURL), readOnly)
	if err != nil {
		return nil, err
	}
	pool := sql.OpenDB(&sqliteConnector{dsn: dsn})
	// Never retire an idle in-memory database or dispatch concurrent writers.
	pool.SetMaxOpenConns(1)
	pool.SetMaxIdleConns(1)
	if err = pool.PingContext(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("database: SQLite connection failed")
	}
	db, err := gorm.Open(sqliteDialect{&sqlite.Dialector{DriverName: "sqlite", Conn: pool}}, &gorm.Config{
		TranslateError: true, SkipDefaultTransaction: s.SkipDefaultTransaction, Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		pool.Close()
		return nil, fmt.Errorf("database: SQLite initialization failed")
	}
	return db, nil
}

type sqliteDialect struct{ *sqlite.Dialector }

func quoteSavepoint(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }

// The upstream SQLite dialector discards savepoint execution errors.
func (sqliteDialect) SavePoint(tx *gorm.DB, name string) error {
	return tx.Exec("SAVEPOINT " + quoteSavepoint(name)).Error
}
func (sqliteDialect) RollbackTo(tx *gorm.DB, name string) error {
	return tx.Exec("ROLLBACK TO SAVEPOINT " + quoteSavepoint(name)).Error
}

func (sqliteDialect) Translate(err error) error {
	e, ok := sqliteError(err)
	if !ok {
		return err
	}
	switch e.Kind {
	case ErrUniqueViolation:
		return errors.Join(gorm.ErrDuplicatedKey, e)
	case ErrForeignKeyViolation:
		return errors.Join(gorm.ErrForeignKeyViolated, e)
	case ErrCheckViolation:
		return errors.Join(gorm.ErrCheckConstraintViolated, e)
	}
	return e
}

func sqliteError(err error) (*Error, bool) {
	var cause *modern.Error
	if !errors.As(err, &cause) {
		return nil, false
	}
	e := &Error{Cause: err}
	switch cause.Code() {
	case sqlite3.SQLITE_CONSTRAINT_UNIQUE, sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY, sqlite3.SQLITE_CONSTRAINT_ROWID:
		e.Kind, e.Code = ErrUniqueViolation, "23505"
	case sqlite3.SQLITE_CONSTRAINT_FOREIGNKEY:
		e.Kind, e.Code = ErrForeignKeyViolation, "23503"
	case sqlite3.SQLITE_CONSTRAINT_TRIGGER:
		if !strings.Contains(cause.Error(), "FOREIGN KEY constraint failed") {
			return nil, false
		}
		e.Kind, e.Code = ErrForeignKeyViolation, "23001"
	case sqlite3.SQLITE_CONSTRAINT_NOTNULL:
		e.Kind, e.Code = ErrNotNullViolation, "23502"
	case sqlite3.SQLITE_CONSTRAINT_CHECK:
		e.Kind, e.Code = ErrCheckViolation, "23514"
		if strings.Contains(cause.Error(), "CHECK constraint failed: cicadel:type:") {
			e.Kind, e.Code = ErrInvalidType, "42804"
		}
	case sqlite3.SQLITE_CONSTRAINT_DATATYPE, sqlite3.SQLITE_MISMATCH:
		e.Kind, e.Code = ErrInvalidType, "42804"
	default:
		switch cause.Code() & 255 {
		case sqlite3.SQLITE_BUSY, sqlite3.SQLITE_LOCKED:
			e.Kind, e.Code = ErrLockNotAvailable, "55P03"
		case sqlite3.SQLITE_INTERRUPT:
			e.Kind, e.Code = ErrCanceled, "57014"
		case sqlite3.SQLITE_READONLY:
			e.Kind, e.Code = ErrReadOnly, "25006"
		case sqlite3.SQLITE_CANTOPEN, sqlite3.SQLITE_IOERR:
			e.Kind, e.Code = ErrConnection, "08006"
		default:
			return nil, false
		}
	}
	return e, true
}

// Register validators only on Cicadel's private driver. Use the same
// decoders as the Go fields so malformed array values cannot enter a row.
var sqliteDriver = func() *modern.Driver {
	d := new(modern.Driver)
	d.MustRegisterDeterministicScalarFunction("cicadel_valid_field", 2, func(_ *modern.FunctionContext, args []driver.Value) (driver.Value, error) {
		s, ok := args[1].(string)
		if !ok {
			return int64(0), nil
		}
		var err error
		switch args[0] {
		case "text[]":
			var value fields.TextArray
			err = value.Scan(s)
		case "bigint[]":
			var value fields.Int64Array
			err = value.Scan(s)
		case "uuid":
			var value fields.UUID
			value, err = fields.ParseUUID(s)
			if value.String() != s {
				return int64(0), nil
			}
		default:
			return int64(0), nil
		}
		if err != nil {
			return int64(0), nil
		}
		return int64(1), nil
	})
	return d
}()

type sqliteConnector struct{ dsn string }

func (c *sqliteConnector) Driver() driver.Driver { return sqliteDriver }
func (c *sqliteConnector) Connect(ctx context.Context) (driver.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	conn, err := sqliteDriver.Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return &sqliteConn{conn.(sqliteDriverConn)}, nil
}

type sqliteDriverConn interface {
	driver.Conn
	driver.ConnBeginTx
	driver.ConnPrepareContext
	driver.ExecerContext
	driver.QueryerContext
}
type sqliteConn struct{ sqliteDriverConn }

func (*sqliteConn) SQLiteConnection() {}

// SQLite accepts bare columns in grouped results and silently chooses a row.
// Keep grouped SQL outside the portable subset until it can be validated.
var sqliteCommentsAndStrings = regexp.MustCompile(`(?s)'(?:''|[^'])*'|/\*.*?\*/|--[^\n]*`)
var sqliteOnlySQL = regexp.MustCompile(`(?i)\b((insert|update)\s+or\s+(abort|ignore|replace|fail|rollback)|replace\s+into|pragma\s+(main\.)?(foreign_keys|ignore_check_constraints|writable_schema)\s*[=(])`)
var postgresOnlySQL = regexp.MustCompile(`(?i)\b(group\s+by|pg_(try_)?advisory_\w+|concurrently|to_tsvector|to_tsquery|ts_rank|ilike)\b`)

func checkSQLiteSQL(q string) error {
	if strings.ContainsAny(q, "'/-") {
		q = sqliteCommentsAndStrings.ReplaceAllString(q, " ")
	}
	if sqliteOnlySQL.MatchString(q) {
		return errors.New("database: SQLite conflict or constraint override is not portable")
	}
	if feature := postgresOnlySQL.FindString(q); feature != "" {
		return fmt.Errorf("database: %s requires PostgreSQL", feature)
	}
	return nil
}
func (c *sqliteConn) Prepare(q string) (driver.Stmt, error) {
	return c.PrepareContext(context.Background(), q)
}
func (c *sqliteConn) PrepareContext(ctx context.Context, q string) (driver.Stmt, error) {
	if err := checkSQLiteSQL(q); err != nil {
		return nil, err
	}
	return c.sqliteDriverConn.PrepareContext(ctx, q)
}
func (c *sqliteConn) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	if err := checkSQLiteSQL(q); err != nil {
		return nil, err
	}
	return c.sqliteDriverConn.ExecContext(ctx, q, args)
}
func (c *sqliteConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	if err := checkSQLiteSQL(q); err != nil {
		return nil, err
	}
	return c.sqliteDriverConn.QueryContext(ctx, q, args)
}

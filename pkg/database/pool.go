package database

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"gorm.io/gorm"
)

const poolKey = "cicadel:pgxpool"

// sharedPool is both the SQL connector and a GORM plugin. Sessions inherit the
// plugin without a global registry. database/sql calls Close on its connector.
type sharedPool struct {
	driver.Connector
	pool          *pgxpool.Pool
	sql           *sql.DB
	maxIdleClosed atomic.Int64
}

func (*sharedPool) Name() string              { return poolKey }
func (*sharedPool) Initialize(*gorm.DB) error { return nil }
func (p *sharedPool) Close() error {
	p.pool.Close()
	return nil
}

func openPool(ctx context.Context, s settings.Settings, readOnly bool) (*sharedPool, error) {
	cfg, err := ParsePoolConfig(s.DatabaseURL)
	if err != nil {
		return nil, err
	}
	if readOnly {
		if cfg.ConnConfig.RuntimeParams == nil {
			cfg.ConnConfig.RuntimeParams = make(map[string]string, 1)
		}
		cfg.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
	}
	if int64(s.MaxOpenConns) > math.MaxInt32 || cfg.HealthCheckPeriod <= 0 {
		return nil, errors.New("database: invalid PostgreSQL pool limits")
	}
	if s.MaxOpenConns > 0 {
		cfg.MaxConns = int32(s.MaxOpenConns)
	}
	cfg.MaxConnLifetime = s.ConnMaxLifetime
	cfg.MaxConnIdleTime = s.ConnMaxIdleTime
	// pgx checks idle duration against this value even when it is zero.
	if cfg.MaxConnIdleTime <= 0 {
		cfg.MaxConnIdleTime = time.Duration(math.MaxInt64)
	}
	maxIdle := min(max(0, s.MaxIdleConns), int(cfg.MaxConns))
	if cfg.MinConns < 0 || cfg.MinIdleConns < 0 || int(max(cfg.MinConns, cfg.MinIdleConns)) > maxIdle {
		return nil, errors.New("database: pool minimum exceeds idle connection limit or is negative")
	}
	p := &sharedPool{}
	if maxIdle < int(cfg.MaxConns) {
		p.limitIdle(cfg, maxIdle)
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, errors.New("database: PostgreSQL pool initialization failed")
	}
	// Equivalent to stdlib.OpenDBFromPool with an owning connector. The
	// standard adapter leaves pgxpool running after sql.DB.Close. Never park
	// connections in database/sql, as that can starve direct pgx borrowers.
	p.Connector = stdlib.GetPoolConnector(pool)
	p.pool = pool
	p.sql = sql.OpenDB(p)
	p.sql.SetMaxIdleConns(0)
	p.sql.SetMaxOpenConns(int(cfg.MaxConns))
	return p, nil
}

// pgxpool has no maximum idle count. Reserve each idle slot before returning
// from AfterRelease, since concurrent callbacks can see the same Stat snapshot.
// Skip these asynchronous hooks entirely for the default idle == open case.
func (p *sharedPool) limitIdle(cfg *pgxpool.Config, limit int) {
	var mu sync.Mutex
	idle := make(map[*pgx.Conn]bool)
	forget := func(c *pgx.Conn) {
		mu.Lock()
		delete(idle, c)
		mu.Unlock()
	}
	// Newly created connections can enter the pool without an acquisition.
	cfg.AfterConnect = func(_ context.Context, c *pgx.Conn) error {
		mu.Lock()
		idle[c] = true
		mu.Unlock()
		return nil
	}
	cfg.PrepareConn = func(_ context.Context, c *pgx.Conn) (bool, error) {
		forget(c)
		return true, nil
	}
	cfg.BeforeClose = forget
	cfg.AfterRelease = func(c *pgx.Conn) bool {
		mu.Lock()
		defer mu.Unlock()
		if len(idle) >= limit {
			p.maxIdleClosed.Add(1)
			return false
		}
		idle[c] = true
		return true
	}
}

// Pool returns the pgx pool owned by Open. Release all borrowed connections
// before calling Close. Never close the returned pool separately. Transactions,
// pinned connections, dry runs and handles without a shared pool return false.
// Native queries bypass GORM clauses, scopes, hooks and error translation.
func Pool(db *gorm.DB) (*pgxpool.Pool, bool) {
	p := attachedPool(db)
	if p == nil {
		return nil, false
	}
	return p.pool, true
}

func attachedPool(db *gorm.DB) *sharedPool {
	if db == nil || db.Config == nil || db.Statement == nil || db.DryRun {
		return nil
	}
	p, ok := db.Plugins[poolKey].(*sharedPool)
	if !ok || db.Statement.ConnPool != p.sql {
		return nil
	}
	return p
}

// ErrNoPool indicates that a native query cannot use the supplied GORM handle.
var ErrNoPool = errors.New("database: native queries require a non-transactional database.Open handle")

// Query runs parameterized PostgreSQL SQL using Pool and collects typed rows.
// Use $1, $2, ... for arguments and include all authorization and soft-delete
// predicates in the SQL. GORM scopes are not applied. Rows close on all paths.
func Query[T any](ctx context.Context, db *gorm.DB, query string, scan pgx.RowToFunc[T], args ...any) ([]T, error) {
	pool, ok := Pool(db)
	if !ok {
		return nil, ErrNoPool
	}
	if db.Error != nil {
		return nil, db.Error
	}
	if scan == nil {
		return nil, errors.New("database: Query requires a row scanner")
	}
	rows, err := pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scan)
}

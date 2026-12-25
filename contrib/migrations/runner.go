package migrations

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/pressly/goose/v3/lock"
)

const ledger = "cicadel_migration_checksums"

type Runner struct {
	DB      *sql.DB
	Catalog *Catalog
}
type ApplyOptions struct {
	Targets       map[string]int64
	App           string
	AllowDataLoss bool
	// LockTimeout and StatementTimeout bound DDL waits on the migration session.
	// Zero leaves the server setting unchanged; negative durations are invalid.
	LockTimeout      time.Duration
	StatementTimeout time.Duration
}

type queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (r Runner) validate() error {
	if r.DB == nil || r.Catalog == nil {
		return fmt.Errorf("database and validated catalog are required")
	}
	return nil
}
func exists(ctx context.Context, q queryer, name string) (bool, error) {
	var found bool
	if sqliteConnection(q) {
		err := q.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name=?)", strings.Trim(name, `"`)).Scan(&found)
		return found, err
	}
	err := q.QueryRowContext(ctx, "SELECT to_regclass($1) IS NOT NULL", name).Scan(&found)
	return found, err
}
func (r Runner) applied(ctx context.Context, q queryer) (map[Ref]string, error) {
	applied := map[Ref]string{}
	found, err := exists(ctx, q, ledger)
	if err != nil {
		return nil, err
	}
	if found {
		rows, err := q.QueryContext(ctx, "SELECT app, version, sha256 FROM "+ledger)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var ref Ref
			var hash string
			if err := rows.Scan(&ref.App, &ref.Version, &hash); err != nil {
				return nil, err
			}
			applied[ref] = hash
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		rows.Close()
	}
	found, err = exists(ctx, q, "cicadel_migration_replacements")
	if err != nil {
		return nil, err
	}
	if found {
		known := map[Ref]string{}
		for _, replacement := range r.Catalog.replacements {
			known[Ref{replacement.App, replacement.Through}] = replacement.SHA256
		}
		rows, err := q.QueryContext(ctx, "SELECT app,through_version,sha256 FROM cicadel_migration_replacements")
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var ref Ref
			var hash string
			if err := rows.Scan(&ref.App, &ref.Version, &hash); err != nil {
				rows.Close()
				return nil, err
			}
			if known[ref] != hash {
				rows.Close()
				return nil, fmt.Errorf("missing or edited applied replacement %s", ref)
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	apps := map[string]bool{}
	for _, m := range r.Catalog.migrations {
		apps[m.Ref.App] = true
	}
	for app := range apps {
		table := "cicadel_" + app + "_versions"
		present, err := exists(ctx, q, table)
		if err != nil {
			return nil, err
		}
		goose := map[Ref]bool{}
		if present {
			query := "SELECT version_id,is_applied FROM (SELECT DISTINCT ON (version_id) version_id,is_applied FROM " + quote(table) + " ORDER BY version_id,id DESC) versions WHERE version_id>0"
			if sqliteConnection(q) {
				query = "SELECT version_id,is_applied FROM (SELECT version_id,is_applied,row_number() OVER (PARTITION BY version_id ORDER BY id DESC) AS rn FROM " + quote(table) + ") WHERE version_id>0 AND rn=1"
			}
			rows, err := q.QueryContext(ctx, query)
			if err != nil {
				return nil, err
			}
			for rows.Next() {
				var version int64
				var yes bool
				if err := rows.Scan(&version, &yes); err != nil {
					rows.Close()
					return nil, err
				}
				if yes {
					goose[Ref{app, version}] = true
				}
			}
			err = rows.Err()
			rows.Close()
			if err != nil {
				return nil, err
			}
		}
		for ref := range goose {
			if _, ok := applied[ref]; !ok {
				return nil, fmt.Errorf("%s was applied by Goose without a recorded checksum; explicit verified adoption is required", ref)
			}
		}
		for ref := range applied {
			if ref.App == app && !goose[ref] {
				return nil, fmt.Errorf("Goose/checksum history mismatch for %s", ref)
			}
		}
	}
	return applied, nil
}

// Inspect reads history without creating tables. The result is advisory: Apply
// rechecks it while holding the same advisory lock as the core Goose runner.
func (r Runner) Inspect(ctx context.Context, targets map[string]int64) ([]Step, error) {
	return r.inspect(ctx, ApplyOptions{Targets: targets})
}

// InspectApp plans a single app against the current history, including required
// dependencies while preserving unrelated apps at their current versions.
func (r Runner) InspectApp(ctx context.Context, app string, target int64) ([]Step, error) {
	return r.inspect(ctx, ApplyOptions{App: app, Targets: map[string]int64{app: target}})
}

func (r Runner) plan(applied map[Ref]string, options ApplyOptions) ([]Step, error) {
	if options.App == "" {
		return r.Catalog.Plan(applied, options.Targets)
	}
	if len(options.Targets) != 1 {
		return nil, fmt.Errorf("single-app migration requires one target")
	}
	target, ok := options.Targets[options.App]
	if !ok {
		return nil, fmt.Errorf("missing target for %s", options.App)
	}
	return r.Catalog.PlanApp(applied, options.App, target)
}

func (r Runner) inspect(ctx context.Context, options ApplyOptions) ([]Step, error) {
	if err := r.validate(); err != nil {
		return nil, err
	}
	conn, err := r.DB.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if err := checkDirty(ctx, conn); err != nil {
		return nil, err
	}
	applied, err := r.applied(ctx, conn)
	if err != nil {
		return nil, err
	}
	return r.plan(applied, options)
}
func (r Runner) withLock(ctx context.Context, fn func(*sql.Conn) error) (result error) {
	if err := r.validate(); err != nil {
		return err
	}
	conn, err := r.DB.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if sqliteConnection(conn) {
		return fn(conn)
	}
	if err := acquireMigrationLock(ctx, conn); err != nil {
		// Cancellation may race lock acquisition. Discard rather than pooling a
		// connection that could retain a session lock.
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		return err
	}
	defer func() {
		release, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var unlocked bool
		err := conn.QueryRowContext(release, "SELECT pg_advisory_unlock($1)", lock.DefaultLockID).Scan(&unlocked)
		if err != nil || !unlocked {
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
			if err == nil {
				err = fmt.Errorf("migration lock was lost")
			}
			result = errors.Join(result, err)
		}
	}()
	return fn(conn)
}

// acquireMigrationLock waits between statements, without retaining a PostgreSQL
// snapshot. A blocking pg_advisory_lock SELECT can deadlock with the lock
// holder's CREATE INDEX CONCURRENTLY, which waits for older snapshots to end.
func acquireMigrationLock(ctx context.Context, conn *sql.Conn) error {
	for {
		var acquired bool
		if err := conn.QueryRowContext(ctx, "SELECT pg_try_advisory_lock($1)", lock.DefaultLockID).Scan(&acquired); err != nil {
			return err
		}
		if acquired {
			return nil
		}
		timer := time.NewTimer(25 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// Apply commits transactional migrations with their Goose history and checksum.
// Concurrent indexes use a durable dirty marker and explicit recovery. Earlier
// committed migrations remain applied; retry validates the full applied graph.
func (r Runner) Apply(ctx context.Context, options ApplyOptions) error {
	return r.withLock(ctx, func(conn *sql.Conn) error {
		if sqliteConnection(conn) {
			return r.applySQLite(ctx, conn, options)
		}
		var serverVersion int
		if err := conn.QueryRowContext(ctx, "SHOW server_version_num").Scan(&serverVersion); err != nil {
			return fmt.Errorf("read PostgreSQL server version: %w", err)
		}
		restore, err := setDDLTimeouts(ctx, conn, options)
		if err != nil {
			return err
		}
		defer restore()
		if err := checkDirty(ctx, conn); err != nil {
			return err
		}
		applied, err := r.applied(ctx, conn)
		if err != nil {
			return err
		}
		if err := r.verifyApplied(ctx, conn, applied); err != nil {
			return err
		}
		steps, err := r.plan(applied, options)
		if err != nil {
			return err
		}
		if err := validatePendingFeatures(steps, serverVersion); err != nil {
			return err
		}
		for _, step := range steps {
			if step.Down && !options.AllowDataLoss {
				return fmt.Errorf("rollback requires AllowDataLoss: Down SQL is not a data backup")
			}
		}
		currentState, e := r.Catalog.state(applied)
		if e != nil {
			return e
		}
		for _, step := range steps {
			prior := currentState
			var expected State
			if step.Down {
				delete(applied, step.Migration.Ref)
				expected, e = r.Catalog.state(applied)
			} else {
				applied[step.Migration.Ref] = step.Migration.SHA256
				if step.Replacement != nil {
					for _, member := range step.Replacement.Members {
						applied[member.Ref] = member.SHA256
					}
					expected, e = r.Catalog.state(applied)
				} else {
					expected, e = applySchemaDelta(prior, step.Migration.Before, step.Migration.Schema)
				}
			}
			if e != nil {
				return e
			}

			if step.Migration.NonTransactional {
				if err := r.applyConcurrent(ctx, conn, step, expected); err != nil {
					return err
				}
				currentState = expected
				continue
			}
			tx, err := conn.BeginTx(ctx, nil)
			if err != nil {
				return err
			}
			err = executeStep(ctx, tx, step, expected, prior)
			if err != nil {
				_ = tx.Rollback()
				return fmt.Errorf("migration %s (down=%t) rolled back: %w", step.Migration.Ref, step.Down, err)
			}
			if err := tx.Commit(); err != nil {
				return fmt.Errorf("commit %s uncertain: inspect history before retry: %w", step.Migration.Ref, err)
			}
			currentState = expected
		}
		return nil
	})
}

func setDDLTimeouts(ctx context.Context, conn *sql.Conn, options ApplyOptions) (func(), error) {
	if options.LockTimeout < 0 || options.StatementTimeout < 0 {
		return nil, fmt.Errorf("DDL timeouts must be nonnegative")
	}
	previous := map[string]string{}
	restore := func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for name, prior := range previous {
			_, _ = conn.ExecContext(cleanup, "SELECT set_config($1,$2,false)", name, prior)
		}
	}
	for _, setting := range []struct {
		name  string
		value time.Duration
	}{{"lock_timeout", options.LockTimeout}, {"statement_timeout", options.StatementTimeout}} {
		if setting.value == 0 {
			continue
		}
		var prior string
		if err := conn.QueryRowContext(ctx, "SELECT current_setting($1)", setting.name).Scan(&prior); err != nil {
			restore()
			return nil, err
		}
		var ignored string
		milliseconds := (setting.value + time.Millisecond - 1) / time.Millisecond
		if err := conn.QueryRowContext(ctx, "SELECT set_config($1,$2,false)", setting.name, fmt.Sprintf("%dms", milliseconds)).Scan(&ignored); err != nil {
			restore()
			return nil, err
		}
		previous[setting.name] = prior
	}
	return restore, nil
}
func executeStep(ctx context.Context, tx *sql.Tx, step Step, expected, prior State) error {
	m := step.Migration
	if err := ensureHistory(ctx, tx, m.Ref.App); err != nil {
		return err
	}
	statement := m.Up
	if step.Down {
		statement = m.Down
	}
	if _, err := tx.ExecContext(ctx, statement); err != nil {
		return err
	}
	if err := verifySchemaTx(ctx, tx, expected); err != nil {
		return fmt.Errorf("post-migration schema verification: %w", err)
	}
	wanted := map[string]bool{}
	for _, t := range expected.Tables {
		wanted[t.Name] = true
	}
	for _, t := range prior.Tables {
		if !wanted[t.Name] {
			found, err := exists(ctx, tx, quote(t.Name))
			if err != nil {
				return err
			}
			if found {
				return fmt.Errorf("removed table %s still exists after migration", t.Name)
			}
		}
	}
	return recordStep(ctx, tx, step)
}
func ensureHistory(ctx context.Context, tx *sql.Tx, app string) error {
	table := quote("cicadel_" + app + "_versions")
	for _, statement := range []string{
		"CREATE TABLE IF NOT EXISTS " + ledger + " (app TEXT NOT NULL,version BIGINT NOT NULL,sha256 TEXT NOT NULL,applied_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,PRIMARY KEY(app,version))",
		"CREATE TABLE IF NOT EXISTS " + table + " (id BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY, version_id BIGINT NOT NULL,is_applied BOOLEAN NOT NULL,tstamp TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP)",
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}
func recordStep(ctx context.Context, tx *sql.Tx, step Step) error {
	m := step.Migration
	table := quote("cicadel_" + m.Ref.App + "_versions")
	members := []ReplacementMember{{m.Ref, m.SHA256}}
	if step.Replacement != nil {
		members = step.Replacement.Members
	}
	for _, member := range members {
		if step.Down {
			if _, err := tx.ExecContext(ctx, "DELETE FROM "+ledger+" WHERE app=$1 AND version=$2", member.Ref.App, member.Ref.Version); err != nil {
				return err
			}
		} else {
			if _, err := tx.ExecContext(ctx, "INSERT INTO "+ledger+"(app,version,sha256) VALUES($1,$2,$3)", member.Ref.App, member.Ref.Version, member.SHA256); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO "+table+"(version_id,is_applied) VALUES($1,$2)", member.Ref.Version, !step.Down); err != nil {
			return err
		}
	}
	if step.Replacement != nil {
		if _, err := tx.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS cicadel_migration_replacements(app TEXT NOT NULL,through_version BIGINT NOT NULL,sha256 TEXT NOT NULL,PRIMARY KEY(app,through_version))"); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO cicadel_migration_replacements(app,through_version,sha256) VALUES($1,$2,$3) ON CONFLICT DO NOTHING", step.Replacement.App, step.Replacement.Through, step.Replacement.SHA256); err != nil {
			return err
		}
	}
	return nil
}

// MigrationStatus reports validated applied/pending state, without loading models.
type MigrationStatus struct {
	Migration Migration
	Applied   bool
}

func (r Runner) Status(ctx context.Context) ([]MigrationStatus, error) {
	var result []MigrationStatus
	err := r.withLock(ctx, func(conn *sql.Conn) error {
		if err := checkDirty(ctx, conn); err != nil {
			return err
		}
		applied, err := r.applied(ctx, conn)
		if err != nil {
			return err
		}
		if _, err := r.Catalog.Plan(applied, nil); err != nil {
			return err
		}
		for _, m := range r.Catalog.Ordered() {
			_, yes := applied[m.Ref]
			result = append(result, MigrationStatus{m, yes})
		}
		return nil
	})
	return result, err
}

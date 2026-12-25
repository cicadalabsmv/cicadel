package migrations

import (
	"context"
	"database/sql"
	"fmt"
)

const dirtyTable = "cicadel_migration_dirty"

func checkDirty(ctx context.Context, q queryer) error {
	found, err := exists(ctx, q, dirtyTable)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	var app string
	var version int64
	err = q.QueryRowContext(ctx, "SELECT app,version FROM "+dirtyTable+" LIMIT 1").Scan(&app, &version)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("nontransactional migration %s:%d is incomplete; inspect the index/data and use explicit recovery", app, version)
}
func (r Runner) applyConcurrent(ctx context.Context, conn *sql.Conn, step Step, expected State) error {
	m := step.Migration
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := ensureHistory(ctx, tx, m.Ref.App); err != nil {
		tx.Rollback()
		return err
	}
	if _, err := tx.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS "+dirtyTable+"(app TEXT NOT NULL,version BIGINT NOT NULL,sha256 TEXT NOT NULL,down BOOLEAN NOT NULL,started_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,PRIMARY KEY(app,version))"); err != nil {
		tx.Rollback()
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO "+dirtyTable+"(app,version,sha256,down) VALUES($1,$2,$3,$4)", m.Ref.App, m.Ref.Version, m.SHA256, step.Down); err != nil {
		tx.Rollback()
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("could not confirm dirty marker; inspect before retry: %w", err)
	}
	statement := m.Up
	if step.Down {
		statement = m.Down
	}
	if _, err := conn.ExecContext(ctx, statement); err != nil {
		return fmt.Errorf("nontransactional migration %s failed and remains dirty; explicit recovery required: %w", m.Ref, err)
	}
	tx, err = conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := verifySchemaTx(ctx, tx, expected); err != nil {
		return fmt.Errorf("nontransactional migration %s schema verification failed; remains dirty: %w", m.Ref, err)
	}
	if err := recordStep(ctx, tx, step); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM "+dirtyTable+" WHERE app=$1 AND version=$2", m.Ref.App, m.Ref.Version); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("nontransactional completion uncertain; inspect history: %w", err)
	}
	return nil
}

// Recover never reruns SQL or assumes success. After deliberate manual repair,
// retry verifies the pre-migration schema and clears the dirty marker. Complete
// verifies the post-migration schema and records the recovered execution. Both
// actions are audited. Invalid indexes must first be inspected and repaired.
func (r Runner) Recover(ctx context.Context, ref Ref, action string) error {
	if action != "retry" && action != "complete" {
		return fmt.Errorf("recovery action must be retry or complete")
	}
	return r.withLock(ctx, func(conn *sql.Conn) error {
		if sqliteConnection(conn) {
			return fmt.Errorf("Recover requires PostgreSQL")
		}
		m, ok := r.Catalog.migrations[ref]
		if !ok || !m.NonTransactional {
			return fmt.Errorf("unknown nontransactional migration %s", ref)
		}
		var hash string
		var down bool
		if err := conn.QueryRowContext(ctx, "SELECT sha256,down FROM "+dirtyTable+" WHERE app=$1 AND version=$2", ref.App, ref.Version).Scan(&hash, &down); err != nil {
			return err
		}
		if hash != m.SHA256 {
			return fmt.Errorf("dirty migration %s was edited", ref)
		}
		applied, err := r.applied(ctx, conn)
		if err != nil {
			return err
		}
		if _, err := r.Catalog.Plan(applied, nil); err != nil {
			return err
		}
		_, already := applied[ref]
		if already != down {
			return fmt.Errorf("dirty direction disagrees with applied history")
		}
		if action == "complete" {
			if down {
				delete(applied, ref)
			} else {
				applied[ref] = hash
			}
		}
		expected, err := r.Catalog.state(applied)
		if err != nil {
			return err
		}
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if err := verifySchemaTx(ctx, tx, expected); err != nil {
			return fmt.Errorf("recovery cannot certify %s state: %w", action, err)
		}
		if action == "complete" {
			if err := recordStep(ctx, tx, Step{Migration: m, Down: down}); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS cicadel_migration_recoveries(app TEXT NOT NULL,version BIGINT NOT NULL,sha256 TEXT NOT NULL,down BOOLEAN NOT NULL,action TEXT NOT NULL,recovered_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP)"); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO cicadel_migration_recoveries(app,version,sha256,down,action) VALUES($1,$2,$3,$4,$5)", ref.App, ref.Version, hash, down, action); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+dirtyTable+" WHERE app=$1 AND version=$2", ref.App, ref.Version); err != nil {
			return err
		}
		return tx.Commit()
	})
}

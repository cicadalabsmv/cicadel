// A disposable PostgreSQL migration lifecycle. SQL artifacts are retained; the
// uniquely named demo schema is removed after the run, including on failure.
package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	migrations "github.com/cicadalabsmv/cicadel/contrib/migrations"
	_ "github.com/jackc/pgx/v5/stdlib"
)

func main() {
	dir := flag.String("dir", "", "new directory for retained migration artifacts (default: temporary directory)")
	flag.Parse()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := run(ctx, os.Getenv("DATABASE_URL"), *dir, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run(ctx context.Context, dsn, dir string, out io.Writer) (result error) {
	if dsn == "" {
		return fmt.Errorf("set DATABASE_URL to a disposable PostgreSQL database")
	}
	if dir == "" {
		var err error
		dir, err = os.MkdirTemp("", "cicadel-workflow-*")
		if err != nil {
			return err
		}
	}
	entries, err := os.ReadDir(dir)
	if err == nil && len(entries) > 0 {
		return fmt.Errorf("artifact directory must be empty")
	}
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	var id [8]byte
	if _, err := rand.Read(id[:]); err != nil {
		return err
	}
	schema := "cicadel_demo_" + hex.EncodeToString(id[:])
	if _, err := db.ExecContext(ctx, "CREATE SCHEMA "+schema+"; SET search_path TO "+schema); err != nil {
		return err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := db.ExecContext(cleanup, "SET search_path TO public; DROP SCHEMA "+schema+" CASCADE")
		if err != nil {
			result = errors.Join(result, fmt.Errorf("clean up demo schema %s: %w", schema, err))
		}
	}()
	fmt.Fprintln(out, "Artifacts:", dir)
	accounts := migrations.Definition{Name: "accounts", Directory: filepath.Join(dir, "accounts"), Models: []any{Account{}}}
	notes := migrations.Definition{Name: "notes", Directory: filepath.Join(dir, "notes"), Models: []any{NoteInitial{}}, References: []migrations.ReferenceSource{{App: "accounts", Version: 1, Directory: accounts.Directory}}}
	if _, err := migrations.Generate(accounts, migrations.Options{Name: "initial"}); err != nil {
		return err
	}
	if _, err := migrations.Generate(notes, migrations.Options{Name: "initial"}); err != nil {
		return err
	}
	runner := func() (migrations.Runner, error) {
		c, err := migrations.Load(accounts, notes)
		return migrations.Runner{DB: db, Catalog: c}, err
	}
	apply := func(options migrations.ApplyOptions) error {
		r, err := runner()
		if err != nil {
			return err
		}
		return r.Apply(ctx, options)
	}
	exec := func(sql string) error { _, err := db.ExecContext(ctx, sql); return err }
	if err := apply(migrations.ApplyOptions{}); err != nil {
		return err
	}
	if err := exec("INSERT INTO workflow_accounts(name) VALUES('Ada'); INSERT INTO workflow_notes(account_id,body) VALUES(1,'42'),(1,NULL)"); err != nil {
		return err
	}
	fmt.Fprintln(out, "Initial schemas and cross-app foreign key applied.")
	notes.Models = []any{NoteRenamed{}}
	if _, err := migrations.Generate(notes, migrations.Options{Name: "rename_body", Changes: []migrations.Change{{Kind: "rename_column", Table: "workflow_notes", Name: "body", To: "text"}}}); err != nil {
		return err
	}
	if err := apply(migrations.ApplyOptions{}); err != nil {
		return err
	}
	if err := apply(migrations.ApplyOptions{Targets: map[string]int64{"notes": 1}, AllowDataLoss: true}); err != nil {
		return err
	}
	var preserved string
	if err := db.QueryRowContext(ctx, "SELECT body FROM workflow_notes WHERE id=1").Scan(&preserved); err != nil || preserved != "42" {
		return fmt.Errorf("rename rollback lost row: %q %v", preserved, err)
	}
	if err := apply(migrations.ApplyOptions{}); err != nil {
		return err
	}
	fmt.Fprintln(out, "Declared rename, rollback and reapplication preserved the row.")
	notes.Models = []any{NoteConverted{}}
	column := migrations.Column{Name: "text", Type: "int64", NotNull: true, Default: &migrations.Literal{Kind: "integer", Value: "0"}}
	if _, err := migrations.Generate(notes, migrations.Options{Name: "convert_backfill", Changes: []migrations.Change{{Kind: "alter_column", Table: "workflow_notes", Name: "text", Column: &column, Using: `"text"::bigint`, Backfill: "'0'", Reason: "parse numeric text; replace historical NULL with zero"}}}); err != nil {
		return err
	}
	if err := apply(migrations.ApplyOptions{}); err != nil {
		return err
	}
	if _, err := migrations.RecordData(notes, "UPDATE workflow_notes SET text=text+1;", "UPDATE workflow_notes SET text=text-1;", migrations.Options{Name: "increment"}); err != nil {
		return err
	}
	if err := apply(migrations.ApplyOptions{}); err != nil {
		return err
	}
	if err := apply(migrations.ApplyOptions{Targets: map[string]int64{"notes": 3}, AllowDataLoss: true}); err != nil {
		return err
	}
	if err := apply(migrations.ApplyOptions{}); err != nil {
		return err
	}
	fmt.Fprintln(out, "Conversion/backfill and historical data migration applied; data migration reversed/reapplied.")
	if _, err := migrations.RecordData(notes, "UPDATE workflow_notes SET text=100/text;", "", migrations.Options{Name: "division"}); err != nil {
		return err
	}
	if err := exec("UPDATE workflow_notes SET text=0 WHERE id=2"); err != nil {
		return err
	}
	if err := apply(migrations.ApplyOptions{}); err == nil || !strings.Contains(err.Error(), "division by zero") {
		return fmt.Errorf("expected transactional data failure, got %v", err)
	}
	if err := exec("UPDATE workflow_notes SET text=1 WHERE id=2"); err != nil {
		return err
	}
	if err := apply(migrations.ApplyOptions{}); err != nil {
		return err
	}
	fmt.Fprintln(out, "Failed transactional data migration rolled back; data repaired and same SQL retried.")
	notes.Models = []any{NoteIndexed{}}
	if _, err := migrations.Generate(notes, migrations.Options{Name: "unique_concurrent", ConcurrentIndex: "workflow_unique_text"}); err != nil {
		return err
	}
	if err := exec("UPDATE workflow_notes SET text=7"); err != nil {
		return err
	}
	if err := apply(migrations.ApplyOptions{}); err == nil || !strings.Contains(err.Error(), "dirty") {
		return fmt.Errorf("expected dirty concurrent index failure, got %v", err)
	}
	if err := exec("UPDATE workflow_notes SET text=id"); err != nil {
		return err
	}
	if err := exec("DROP INDEX CONCURRENTLY workflow_unique_text"); err != nil {
		return err
	}
	r, err := runner()
	if err != nil {
		return err
	}
	if err := r.Recover(ctx, migrations.Ref{App: "notes", Version: 6}, "retry"); err != nil {
		return err
	}
	if err := r.Apply(ctx, migrations.ApplyOptions{}); err != nil {
		return err
	}
	if err := r.Verify(ctx); err != nil {
		return err
	}
	fmt.Fprintln(out, "Concurrent index failure repaired explicitly, retried and schema verified.")
	return nil
}

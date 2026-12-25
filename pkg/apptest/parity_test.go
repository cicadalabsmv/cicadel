package apptest_test

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/contrib/migrations"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/jobs"
	"github.com/cicadalabsmv/cicadel/pkg/pgsearch"
	"gorm.io/gorm"
)

// Run unchanged in the SQLite and PostgreSQL CI jobs.
func TestDatabaseParity(t *testing.T) {
	f := apptest.NewDatabase(t)
	db, ctx := f.DB, t.Context()
	dialect := "sqlite"
	if os.Getenv("CICADEL_TEST_DATABASE_URL") != "" {
		dialect = "postgres"
	}
	if database.Dialect(db) != dialect {
		t.Fatal(database.Dialect(db))
	}
	def := migrations.Definition{Name: "portable", Directory: t.TempDir()}
	state := migrations.State{Tables: []migrations.Table{
		{Name: "owners", Columns: []migrations.Column{
			{Name: "tenant", Type: "int64", NotNull: true, Primary: true},
			{Name: "code", Type: "varchar", Size: 5, NotNull: true, Primary: true},
		}},
		{Name: "entries", Columns: []migrations.Column{
			{Name: "id", Type: "int64", NotNull: true, Primary: true, Identity: true},
			{Name: "tenant", Type: "int64", NotNull: true},
			{Name: "owner", Type: "varchar", Size: 5, NotNull: true},
			{Name: "amount", Type: "int16", NotNull: true},
		}, Indexes: []migrations.Index{{Name: "entries_amount", Columns: []string{"amount"}, Unique: true}},
			Checks:      []migrations.CheckConstraint{{Name: "positive_amount", Expression: "amount > 0"}},
			ForeignKeys: []migrations.ForeignKey{{Name: "entries_owner", Columns: []string{"tenant", "owner"}, Table: "owners", References: []string{"tenant", "code"}, OnDelete: "CASCADE", OnUpdate: "CASCADE"}}},
	}}
	if _, err := migrations.Record(def, state, migrations.Options{}); err != nil {
		t.Fatal(err)
	}
	apptest.Migrate(t, db, cicadel.App{Name: def.Name, Migrations: os.DirFS(def.Directory)})
	run := func(query string) {
		t.Helper()
		if err := db.Exec(query).Error; err != nil {
			t.Fatal(query, err)
		}
	}
	run("INSERT INTO owners VALUES (1,'abc')")
	run("INSERT INTO entries(tenant,owner,amount) VALUES(1,'abc',10)")
	const insert = "INSERT INTO entries(tenant,owner,amount) VALUES"
	for _, tc := range []struct {
		sql  string
		kind error
	}{
		{"INSERT INTO owners VALUES (1,'abc')", database.ErrUniqueViolation},
		{insert + "(1,'abc',10)", database.ErrUniqueViolation},
		{insert + "(2,'abc',20)", database.ErrForeignKeyViolation},
		{insert + "(1,'abc',NULL)", database.ErrNotNullViolation},
		{insert + "(1,'abc',-1)", database.ErrCheckViolation},
		{insert + "(1,'abc','invalid')", database.ErrInvalidType},
		{insert + "(1,'abc',50000)", database.ErrInvalidType},
		{"INSERT INTO owners VALUES (2,'excessive')", database.ErrInvalidType},
		{"SELECT owner, count(*) FROM entries GROUP BY tenant", nil},
	} {
		err := db.Exec(tc.sql).Error
		if err == nil {
			t.Fatalf("accepted %s", tc.sql)
		}
		if tc.kind != nil {
			e, ok := database.Classify(err)
			if !ok || !errors.Is(e, tc.kind) {
				t.Fatalf("%s: %v, want %v", tc.sql, err, tc.kind)
			}
		}
	}
	run("UPDATE owners SET code='def' WHERE tenant=1")
	var owner string
	if err := db.Raw("SELECT owner FROM entries").Scan(&owner).Error; err != nil || owner != "def" {
		t.Fatal(owner, err)
	}
	run("DELETE FROM owners")
	var n int
	if err := db.Raw("SELECT count(*) FROM entries").Scan(&n).Error; err != nil || n != 0 {
		t.Fatal(n, err)
	}

	var hooks []int
	hook := func(tx *gorm.DB, i int) error {
		return database.OnCommit(tx, func(context.Context) error { hooks = append(hooks, i); return nil })
	}
	stop := errors.New("rollback")
	tries := 0
	err := database.AtomicRetry(ctx, db, database.RetryOptions{BaseDelay: time.Microsecond}, func(tx *gorm.DB) error {
		tries++
		if err := tx.Exec("INSERT INTO owners VALUES(1,'one')").Error; err != nil {
			return err
		}
		if err := hook(tx, tries); err != nil {
			return err
		}
		if tries == 1 {
			return &database.Error{Kind: database.ErrSerializationFailure}
		}
		if err := database.Atomic(ctx, tx, func(inner *gorm.DB) error {
			if err := inner.Exec("INSERT INTO owners VALUES(2,'two')").Error; err != nil {
				return err
			}
			if err := hook(inner, 3); err != nil {
				return err
			}
			return stop
		}); !errors.Is(err, stop) {
			t.Fatalf("savepoint: %v", err)
		}
		func() {
			defer func() {
				if recover() != stop {
					t.Fatal("panic did not propagate")
				}
			}()
			_ = database.Atomic(ctx, tx, func(inner *gorm.DB) error {
				if err := hook(inner, 4); err != nil {
					return err
				}
				panic(stop)
			})
		}()
		if len(hooks) != 0 {
			t.Fatal("hook fired before commit")
		}
		return database.Atomic(ctx, tx, func(inner *gorm.DB) error { return hook(inner, 5) })
	})
	if err != nil || !reflect.DeepEqual(hooks, []int{2, 5}) {
		t.Fatal(err, hooks)
	}
	if err := db.Raw("SELECT count(*) FROM owners").Scan(&n).Error; err != nil || n != 1 {
		t.Fatal(n, err)
	}
}

func TestSQLiteDefaultAndRequiredIntegration(t *testing.T) {
	t.Setenv("CICADEL_TEST_DATABASE_URL", "")
	t.Setenv("DATABASE_URL", "postgres://unreachable.invalid/app")
	t.Setenv("CICADEL_TEST_REQUIRE_INTEGRATION", "")
	f := apptest.NewDatabase(t)
	if database.Dialect(f.DB) != "sqlite" {
		t.Fatal("expected isolated SQLite")
	}
	if err := jobs.Migrate(t.Context(), f.SQL); err == nil {
		t.Fatal("River migration accepted SQLite")
	}
	if _, err := jobs.NewProducer(f.SQL); err == nil {
		t.Fatal("River producer accepted SQLite")
	}
	scope, err := pgsearch.Match(pgsearch.Vector{TSVectorColumn: "search"}, "example", pgsearch.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.DB.Table("records").Scopes(scope).Find(&[]storeNote{}).Error; err == nil || !strings.Contains(err.Error(), "requires PostgreSQL") {
		t.Fatal(err)
	}
	t.Setenv("CICADEL_TEST_REQUIRE_INTEGRATION", "1")
	expectFatal(t, "CICADEL_TEST_DATABASE_URL", func(tb testing.TB) { apptest.NewDatabase(tb) })
}

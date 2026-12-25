package database_test

import (
	"context"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"gorm.io/gorm"
)

type replicaRouter struct{}

func (replicaRouter) ReadAlias(app, model string) string  { return "replica" }
func (replicaRouter) WriteAlias(app, model string) string { return "default" }

func TestAliasesIndependentPools(t *testing.T) {
	first, second := postgres.New(t), postgres.New(t)
	s := settings.Defaults()
	s.Debug = true
	s.DatabaseURL = first.URL
	s.Databases = map[string]settings.DatabaseAlias{"replica": {URL: second.URL, MaxOpenConns: 2, MaxIdleConns: 1, ConnMaxLifetime: time.Minute}}
	a, err := database.OpenAliases(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := a.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := a.For("missing"); err == nil {
		t.Fatal("undeclared alias accepted")
	}
	primary, err := a.For("default")
	if err != nil {
		t.Fatal(err)
	}
	replica, err := a.For("replica")
	if err != nil {
		t.Fatal(err)
	}
	if !primary.SkipDefaultTransaction || replica.SkipDefaultTransaction {
		t.Fatal("named alias did not retain its independent transaction setting")
	}
	if err := primary.Exec("CREATE TABLE alias_proof (value text)").Error; err != nil {
		t.Fatal(err)
	}
	if replica.Migrator().HasTable("alias_proof") {
		t.Fatal("alias leaked into another database")
	}
	if status, err := a.Health(context.Background()); err != nil || status["replica"].MaxOpen != 2 {
		t.Fatalf("health = %v, %v", status, err)
	}
	a.WithRouter(replicaRouter{})
	if read, err := a.Read("app", "model", nil); err != nil || read != replica {
		t.Fatalf("read routing: %v", err)
	}
	if write, err := a.Write("app", "model", nil); err != nil || write != primary {
		t.Fatalf("write routing: %v", err)
	}
	if err := database.Atomic(t.Context(), primary, func(tx *gorm.DB) error {
		read, err := a.Read("app", "model", tx)
		if err != nil || read != tx {
			t.Fatalf("transaction read: %v", err)
		}
		return database.Atomic(t.Context(), replica, func(other *gorm.DB) error {
			if other == tx {
				t.Fatal("different aliases shared a transaction")
			}
			return nil
		})
	}); err != nil {
		t.Fatal(err)
	}
	var hooks []string
	if err := database.Atomic(t.Context(), primary, func(tx *gorm.DB) error {
		if err := database.OnCommit(tx, func(context.Context) error { hooks = append(hooks, "default"); return nil }); err != nil {
			return err
		}
		return database.Atomic(t.Context(), replica, func(other *gorm.DB) error {
			return database.OnCommit(other, func(context.Context) error { hooks = append(hooks, "replica"); return nil })
		})
	}); err != nil {
		t.Fatal(err)
	}
	if len(hooks) != 2 || hooks[0] != "replica" || hooks[1] != "default" {
		t.Fatal("different-alias post-commit order", hooks)
	}
	if err := database.AtomicRetry(t.Context(), replica, database.RetryOptions{}, func(tx *gorm.DB) error {
		return database.OnCommit(tx, func(context.Context) error { hooks = append(hooks, "retry"); return nil })
	}); err != nil {
		t.Fatal(err)
	}
	if len(hooks) != 3 || hooks[2] != "retry" {
		t.Fatal("retry post-commit hook", hooks)
	}
}

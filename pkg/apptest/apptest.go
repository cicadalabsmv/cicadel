// Package apptest provides isolated application fixtures, HTTP clients, and
// assertions that work with Go testing, subtests, fuzzing, and the race detector.
//
// New builds and starts an application from apps; FromManager starts the
// application a project's Build function composed. MigratedDB returns an
// isolated SQLite or PostgreSQL database with recorded migrations applied, for store
// tests that need no application. Database isolation and query budgets are
// in apptest/postgres.
package apptest

import (
	"context"
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"testing"
	"time"
)

// Check constructs two fresh hosts to catch global registries and one-shot app
// factories. Include required dependency apps in the returned slice.
func Check(t testing.TB, factory func() []cicadel.App) {
	t.Helper()
	for range 2 {
		func() {
			s := settings.Defaults()
			s.Debug = true
			app, e := cicadel.New(s, factory())
			if e != nil {
				t.Fatal(e)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			defer func() {
				closeCtx, closeCancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer closeCancel()
				if e := app.Close(closeCtx); e != nil {
					t.Error(e)
				}
			}()
			if e = app.Check(ctx); e != nil {
				t.Fatal(e)
			}
			if e = app.Start(ctx); e != nil {
				t.Fatal(e)
			}
			if e = app.Start(ctx); e != nil {
				t.Fatal(e)
			}
		}()
	}
}

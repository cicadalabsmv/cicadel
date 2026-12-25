package apptest

import (
	"context"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/management"
)

// FromManager starts the application of a project build and returns it,
// ready for NewClient or StartServer. Use it to drive the whole project, as
// project.Build composes it, from an integration test:
//
//	manager, closeProject, err := project.Build(t.Context())
//	if err != nil {
//		t.Fatal(err)
//	}
//	t.Cleanup(closeProject)
//	if err := manager.Run(t.Context(), []string{"migrate"}); err != nil {
//		t.Fatal(err)
//	}
//	app := apptest.FromManager(t, manager)
//	apptest.NewClient(app).Get(t, "/").Status(t, 200)
//
// A built application answers every request with "503 Application is not
// running" until Start has run; manage.go runserver calls it, a test must
// too. FromManager calls manager.App.Start and registers Close with
// t.Cleanup before starting, so a failed start is cleaned up as well.
//
// cleanup functions run after the application has closed, in the order
// given. Pass the close function project.Build returned here instead of
// registering it yourself when nothing has to run between Build and Start:
//
//	app := apptest.FromManager(t, manager, closeProject)
//
// Start runs the installed apps' Start hooks, which may read the database:
// apply migrations first, as above, when the test database is empty.
func FromManager(t testing.TB, manager management.Manager, cleanup ...func()) *cicadel.Application {
	t.Helper()
	app := manager.App
	if app == nil {
		t.Fatal("apptest: manager has no application; check the error project.Build returned")
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := app.Close(ctx); err != nil {
			t.Errorf("close test application: %v", err)
		}
		for _, fn := range cleanup {
			if fn != nil {
				fn()
			}
		}
	})
	if err := app.Start(t.Context()); err != nil {
		t.Fatalf("start test application: %v", err)
	}
	return app
}

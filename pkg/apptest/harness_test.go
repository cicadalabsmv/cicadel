package apptest

import (
	"context"
	"errors"
	"testing"

	"github.com/cicadalabsmv/cicadel"
)

func TestCheckFreshFactories(t *testing.T) {
	created, started, closed := 0, 0, 0
	Check(t, func() []cicadel.App {
		created++
		return []cicadel.App{{Name: "fresh", Start: func(context.Context) (cicadel.Cleanup, error) {
			started++
			return func(context.Context) error { closed++; return nil }, nil
		}}}
	})
	if created != 2 || started != 2 || closed != 2 {
		t.Fatalf("factory=%d start=%d close=%d", created, started, closed)
	}
}

func TestNewReportsFailures(t *testing.T) {
	for _, phase := range []string{"construct", "check", "start"} {
		t.Run(phase, func(t *testing.T) {
			spy := &assertionSpy{TB: t}
			app := cicadel.App{Name: "failure"}
			switch phase {
			case "construct":
				app.Name = ""
			case "check":
				app.Checks = map[string]cicadel.Check{"failure": func(context.Context) error { return errors.New("expected check failure") }}
			case "start":
				app.Start = func(context.Context) (cicadel.Cleanup, error) { return nil, errors.New("expected startup failure") }
			}
			func() { defer func() { recover() }(); New(spy, Settings(), []cicadel.App{app}) }()
			if len(spy.errors) != 1 {
				t.Fatalf("failure not reported: %v", spy.errors)
			}
		})
	}
}

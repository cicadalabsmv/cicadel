package management

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"reflect"
	"testing"
)

func TestPackageCommandLifecycle(t *testing.T) {
	var events []string
	s := settings.Defaults()
	s.Debug = true
	failure := errors.New("command failed")
	a, e := cicadel.New(s, []cicadel.App{{Name: "plugin", Checks: map[string]cicadel.Check{"config": func(context.Context) error { events = append(events, "check"); return nil }}, Start: func(context.Context) (cicadel.Cleanup, error) {
		events = append(events, "start")
		return func(context.Context) error { events = append(events, "stop"); return nil }, nil
	}, Commands: map[string]cicadel.Command{"hello": func(ctx context.Context, args []string) error {
		events = append(events, "command:"+args[0])
		return failure
	}}}})
	if e != nil {
		t.Fatal(e)
	}
	m := Manager{App: a}
	if e = m.Run(context.Background(), []string{"plugin:hello", "world"}); !errors.Is(e, failure) {
		t.Fatal(e)
	}
	if !reflect.DeepEqual(events, []string{"check", "start", "command:world", "stop"}) {
		t.Fatal(events)
	}
}
func TestCheckAndAppsDoNotStart(t *testing.T) {
	s := settings.Defaults()
	s.Debug = true
	started := false
	a, _ := cicadel.New(s, []cicadel.App{{Name: "plugin", Start: func(context.Context) (cicadel.Cleanup, error) { started = true; return nil, nil }}})
	var out bytes.Buffer
	m := Manager{App: a, Output: &out}
	for _, cmd := range []string{"check", "apps"} {
		if e := m.Run(context.Background(), []string{cmd}); e != nil {
			t.Fatal(e)
		}
	}
	if started {
		t.Fatal("inspection started services")
	}
	if out.String() != "System checks passed.\nplugin (local)\n" {
		t.Fatal(out.String())
	}
}
func TestCannotOverrideCommands(t *testing.T) {
	s := settings.Defaults()
	s.Debug = true
	command := func(context.Context, []string) error { return nil }
	a, _ := cicadel.New(s, []cicadel.App{{Name: "plugin", Commands: map[string]cicadel.Command{"ping": command}}})
	for _, name := range []string{"migrate", "plugin:ping"} {
		m := Manager{App: a, Commands: map[string]Command{name: command}}
		if e := m.Run(context.Background(), []string{name}); e == nil {
			t.Fatal("command replaced", name)
		}
	}
}
func TestRequiredProvider(t *testing.T) {
	s := settings.Defaults()
	s.Debug = true
	a, e := cicadel.New(s, []cicadel.App{{Name: "dbapp", Manifest: &cicadel.Manifest{Module: "example.com/dbapp", Version: "v1.0.0", API: cicadel.AppAPIVersion, Providers: []string{"postgres"}}}})
	if e != nil {
		t.Fatal(e)
	}
	m := Manager{App: a}
	if e = m.Run(context.Background(), []string{"check"}); e == nil {
		t.Fatal("missing provider accepted")
	}
	if e = a.CheckDatabase("sqlite"); e == nil {
		t.Fatal("unsupported provider accepted")
	}
	if e = a.CheckDatabase("postgres"); e != nil {
		t.Fatal(e)
	}
}

func TestBuildCommandIsOffline(t *testing.T) {
	s := settings.Defaults()
	s.Debug = true
	called := false
	command := func(context.Context, []string) error { called = true; return nil }
	a, err := cicadel.New(s, []cicadel.App{{Name: "offline", Manifest: &cicadel.Manifest{Module: "example.com/offline", Version: "v1.0.0", API: cicadel.AppAPIVersion, Providers: []string{"postgres"}},
		Checks:        map[string]cicadel.Check{"runtime": func(context.Context) error { t.Fatal("runtime check ran"); return nil }},
		Start:         func(context.Context) (cicadel.Cleanup, error) { t.Fatal("runtime hook ran"); return nil, nil },
		BuildCommands: map[string]cicadel.Command{"generate": command}, Commands: map[string]cicadel.Command{"query": command}}})
	if err != nil {
		t.Fatal(err)
	}
	m := Manager{App: a}
	if err = m.Run(context.Background(), []string{"offline:generate"}); err != nil || !called {
		t.Fatal(err)
	}
	called = false
	if err = m.Run(context.Background(), []string{"offline:query"}); err == nil || called {
		t.Fatal("runtime command bypassed database validation")
	}
	if _, err = cicadel.New(s, []cicadel.App{{Name: "duplicate", BuildCommands: map[string]cicadel.Command{"same": command}, Commands: map[string]cicadel.Command{"same": command}}}); err == nil {
		t.Fatal("accepted duplicate command")
	}
}

func TestHelpListsCommandsWithoutRuntime(t *testing.T) {
	s := settings.Defaults()
	s.Debug = true
	forbidden := func(context.Context, []string) error { t.Fatal("help invoked a command"); return nil }
	a, err := cicadel.New(s, []cicadel.App{{Name: "plugin", Commands: map[string]Command{"hello": forbidden}, Checks: map[string]cicadel.Check{"config": func(context.Context) error { t.Fatal("help ran checks"); return nil }}}})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	m := Manager{App: a, Output: &out, Commands: map[string]Command{"project": forbidden}}
	for _, alias := range []string{"help", "--help", "-h"} {
		out.Reset()
		if err := m.Run(context.Background(), []string{alias}); err != nil {
			t.Fatal(err)
		}
		if out.String() != "apps\ncheck\ncollectstatic\ndbshell\ndescribe\ndumpdata\nfindstatic\ngeneratequeries\nhelp\ninspectdb\nloaddata\nmakemigrations\nmigrate\nmodels\nplugin:hello\nproject\nroutes\nrunserver\nshowmigrations\nsqlmigrate\nsquashmigrations\nworker\n" {
			t.Fatal(out.String())
		}
	}
	if err := m.Run(context.Background(), []string{"help", "extra"}); err == nil {
		t.Fatal("extra help argument accepted")
	}
}

func TestCheckFlagsAndExitCodes(t *testing.T) {
	s := settings.Defaults()
	s.Debug = true
	a, err := cicadel.New(s, []cicadel.App{{Name: "plugin", SystemChecks: map[string]cicadel.SystemCheck{"config": {Run: func(context.Context) []cicadel.CheckMessage {
		return []cicadel.CheckMessage{{ID: "optional", Severity: cicadel.Warning, Message: "Choose a value."}}
	}}}}})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	m := Manager{App: a, Output: &out}
	for _, test := range []struct {
		args []string
		code int
	}{
		{[]string{"check", "--json"}, 0}, {[]string{"check", "--fail-level", "warning"}, 1},
		{[]string{"check", "--deploy", "--json"}, 1}, {[]string{"check", "--fail-level", "bad"}, 2},
		{[]string{"check", "--invalid"}, 2}, {[]string{"check", "extra"}, 2}, {[]string{"check", "--help"}, 0},
		{[]string{"unknown"}, 2}, {[]string{"help", "check"}, 0},
	} {
		out.Reset()
		if err := m.Run(context.Background(), test.args); ExitCode(err) != test.code {
			t.Fatalf("%v: %v (%d)", test.args, err, ExitCode(err))
		}
	}
	if ExitCode(context.Canceled) != 130 {
		t.Fatal("cancellation exit code")
	}
}

func TestCleanupFailureCannotBecomeSuccessfulHelp(t *testing.T) {
	err := errors.Join(flag.ErrHelp, errors.New("cleanup failed"))
	if ExitCode(fmt.Errorf("command: %w", err)) != 1 {
		t.Fatal("cleanup failure hidden by help")
	}
	if ExitCode(errors.Join(flag.ErrHelp, nil)) != 0 {
		t.Fatal("help alone failed")
	}
}

func TestIsOfflineSettingsCommand(t *testing.T) {
	offline := [][]string{
		{"makemigrations", "blog", "--name", "initial"},
		{"sqlmigrate", "accounts", "001"},
		{"models"},
		{"apps"},
		{"routes"},
		{"routes", "--skip-db"},
		{"describe"},
		{"describe", "--skip-db"},
		{"findstatic", "project/app.css"},
		{"collectstatic", "public"},
		{"check", "--skip-db"},
		{"openapi"},
		{"help"},
		{"runserver", "--help"},
	}
	for _, args := range offline {
		if !IsOfflineSettingsCommand(args) {
			t.Errorf("IsOfflineSettingsCommand(%v) = false, want true", args)
		}
	}

	online := [][]string{
		nil,
		{"runserver"},
		{"worker"},
		{"migrate"},
		{"showmigrations"},
		{"check"},
		{"check", "--deploy"},
		{"check", "--skip-db", "--deploy"},
		{"models", "--live"},
		{"squashmigrations", "blog", "002", "--retire"},
	}
	for _, args := range online {
		if IsOfflineSettingsCommand(args) {
			t.Errorf("IsOfflineSettingsCommand(%v) = true, want false", args)
		}
	}
}

package management

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/events"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
)

type mailerConfig struct {
	From     string `setting:"FROM"`
	Password string `setting:"PASSWORD,secret"`
	Retries  int    `setting:"RETRIES"`
}

func mailerHost(t *testing.T, env map[string]string) *cicadel.Application {
	t.Helper()
	s := settings.Defaults()
	s.Debug = true
	s, err := settings.LoadWith(s, func(key string) (string, bool) { v, ok := env[key]; return v, ok })
	if err != nil {
		t.Fatal(err)
	}
	a, err := cicadel.New(s, []cicadel.App{{Name: "mailer", Settings: settings.NewPackage(mailerConfig{From: "noreply@example.com", Password: "default-pass", Retries: 2})}})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestAppsListsPackageSettingsRedacted(t *testing.T) {
	var out bytes.Buffer
	m := Manager{App: mailerHost(t, map[string]string{"CICADEL_MAILER_PASSWORD": "hunter2", "CICADEL_MAILER_RETRIES": "5"}), Output: &out}
	if err := m.Run(context.Background(), []string{"apps"}); err != nil {
		t.Fatal(err)
	}
	want := "mailer (local)\n" +
		"  CICADEL_MAILER_FROM=\"noreply@example.com\" (default)\n" +
		"  CICADEL_MAILER_PASSWORD=\"[redacted]\" (environment)\n" +
		"  CICADEL_MAILER_RETRIES=\"5\" (environment)\n"
	if out.String() != want {
		t.Fatalf("apps output:\n%s", out.String())
	}
}

func TestAppsReportsConventionalSource(t *testing.T) {
	type routerConfig struct {
		APIKey string `setting:"API_KEY,secret,env=OPENROUTER_API_KEY"`
		Model  string `setting:"MODEL,env=OPENROUTER_MODEL"`
	}
	s := settings.Defaults()
	s.Debug = true
	s, err := settings.LoadWith(s, func(key string) (string, bool) { return "sk-hunter2", key == "OPENROUTER_API_KEY" })
	if err != nil {
		t.Fatal(err)
	}
	a, err := cicadel.New(s, []cicadel.App{{Name: "router", Settings: settings.NewPackage(routerConfig{Model: "small"})}})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := (&Manager{App: a, Output: &out}).Run(context.Background(), []string{"apps"}); err != nil {
		t.Fatal(err)
	}
	want := "router (local)\n" +
		"  CICADEL_ROUTER_API_KEY=\"[redacted]\" (conventional OPENROUTER_API_KEY)\n" +
		"  CICADEL_ROUTER_MODEL=\"small\" (default)\n"
	if out.String() != want {
		t.Fatalf("apps output:\n%s", out.String())
	}
}

func TestCheckJSONReportsPackageSettingsWithoutValues(t *testing.T) {
	var out bytes.Buffer
	m := Manager{App: mailerHost(t, map[string]string{"CICADEL_MAILER_PASSWORD": "hunter2", "CICADEL_MAILER_RETRIES": "many-hunter3"}), Output: &out}
	err := m.Run(context.Background(), []string{"check", "--json"})
	if err == nil || ExitCode(err) == 0 {
		t.Fatalf("invalid package settings passed check: %v", err)
	}
	got := out.String()
	if !strings.Contains(got, `"id":"mailer:settings:invalid"`) || !strings.Contains(got, "CICADEL_MAILER_RETRIES must be an integer in range") {
		t.Fatalf("check output %s", got)
	}
	if strings.Contains(got, "hunter") || strings.Contains(err.Error(), "hunter") {
		t.Fatalf("check printed a value: %s / %v", got, err)
	}
}

func TestAppsListsEventsAndCommandsReceiveDispatcher(t *testing.T) {
	type ping struct{}
	pinged := events.New[ping]("pinger", "pinged")
	received := 0
	s := settings.Defaults()
	s.Debug = true
	a, err := cicadel.New(s, []cicadel.App{
		{Name: "pinger", Events: []events.Declaration{pinged}},
		{Name: "listener", DependsOn: []string{"pinger"}, Subscriptions: []events.Subscription{pinged.Handle(func(context.Context, ping) error { received++; return nil })}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	m := Manager{App: a, Output: &out, Commands: map[string]Command{"ping": func(ctx context.Context, _ []string) error { return pinged.Emit(ctx, ping{}) }}}
	if err := m.Run(context.Background(), []string{"apps"}); err != nil {
		t.Fatal(err)
	}
	if want := "pinger (local)\n  emits pinger.pinged\nlistener (local)\n  handles pinger.pinged\n"; out.String() != want {
		t.Fatalf("apps output:\n%s\nwant:\n%s", out.String(), want)
	}
	if err := m.Run(context.Background(), []string{"ping"}); err != nil || received != 1 {
		t.Fatalf("project command emission: err=%v received=%d", err, received)
	}
}

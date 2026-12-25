package cicadeltest

import (
	"context"
	"github.com/cicadalabsmv/cicadel"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/jobs"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
)

type configArgs struct{}

func (configArgs) Kind() string { return "config_args" }

type configWorker struct {
	river.WorkerDefaults[configArgs]
}

func (configWorker) Work(context.Context, *river.Job[configArgs]) error { return nil }

func workerApp(queues map[string]int) cicadel.App {
	return cicadel.App{Name: "mail", Jobs: &jobs.Jobs{
		Workers: func(w *river.Workers) error { return river.AddWorkerSafely(w, configWorker{}) },
		Queues:  queues,
	}}
}

func TestJobQueueValidation(t *testing.T) {
	s := settings.Defaults()
	s.Debug = true
	if _, err := cicadel.New(s, []cicadel.App{workerApp(map[string]int{"Mail Queue": 1})}); err == nil || !strings.Contains(err.Error(), "app mail jobs: invalid queue name") {
		t.Fatal(err)
	}
	env := func(value string) settings.Settings {
		loaded, err := settings.LoadWith(s, func(key string) (string, bool) {
			if key == jobs.QueuesEnv {
				return value, true
			}
			return "", false
		})
		if err != nil {
			t.Fatal(err)
		}
		return loaded
	}
	if _, err := cicadel.New(env("mail=lots"), []cicadel.App{workerApp(nil)}); err == nil || !strings.Contains(err.Error(), jobs.QueuesEnv) {
		t.Fatal(err)
	}
	app, err := cicadel.New(env("outbound=7,default=3"), []cicadel.App{workerApp(map[string]int{"outbound": 2})})
	if err != nil {
		t.Fatal(err)
	}
	if !app.UsesJobs() {
		t.Fatal("jobs not detected")
	}
	config, err := app.WorkerConfig(jobs.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if config.Queues["outbound"].MaxWorkers != 7 || config.Queues["default"].MaxWorkers != 3 || config.SoftStopTimeout != s.ShutdownTimeout {
		t.Fatal(config.Queues, config.SoftStopTimeout)
	}
	// Job contexts are derived from the application context.
	if len(config.Middleware) != 1 {
		t.Fatal(config.Middleware)
	}
	err = config.Middleware[0].(rivertype.WorkerMiddleware).Work(context.Background(), &rivertype.JobRow{}, func(ctx context.Context) error {
		if urls.RouterFrom(ctx) != app.Router {
			t.Fatal("job context lacks the application router")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// Overriding an undeclared queue is rejected when building workers.
	app, err = cicadel.New(env("outbund=7"), []cicadel.App{workerApp(map[string]int{"outbound": 2})})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.WorkerConfig(jobs.Options{}); err == nil || !strings.Contains(err.Error(), `queue "outbund" is not declared`) {
		t.Fatal(err)
	}
	plain, err := cicadel.New(s, []cicadel.App{{Name: "plain"}})
	if err != nil || plain.UsesJobs() {
		t.Fatal(err)
	}
}

func TestJobKindOwnershipCheck(t *testing.T) {
	s := settings.Defaults()
	s.Debug = true
	other := workerApp(nil)
	other.Name = "billing"
	other.DependsOn = []string{"mail"}
	app, err := cicadel.New(s, []cicadel.App{workerApp(nil), other})
	if err != nil {
		t.Fatal(err)
	}
	messages, err := app.SystemChecks(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, message := range messages {
		if message.ID == "jobs:workers" && message.Severity == cicadel.Error && strings.Contains(message.Message, "already registered by app mail") {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing jobs:workers diagnostic: %+v", messages)
	}
	if err := app.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "check jobs:workers") {
		t.Fatalf("Start accepted a duplicate job kind: %v", err)
	}
	single, err := cicadel.New(s, []cicadel.App{workerApp(nil)})
	if err != nil {
		t.Fatal(err)
	}
	if err := single.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
}

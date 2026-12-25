package jobs_test

import (
	"context"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/jobs"
	"github.com/riverqueue/river"
)

type otherArgs struct{}

func (otherArgs) Kind() string { return "cicadel_other" }

type otherWorker struct {
	river.WorkerDefaults[otherArgs]
}

func (otherWorker) Work(context.Context, *river.Job[otherArgs]) error { return nil }

func TestCheckNamesKindOwners(t *testing.T) {
	both := func(w *river.Workers) error {
		if err := river.AddWorkerSafely(w, otherWorker{}); err != nil {
			return err
		}
		return river.AddWorkerSafely(w, pingWorker{})
	}
	panicking := func(w *river.Workers) error { river.AddWorker(w, pingWorker{}); return nil }
	apps := func(second func(*river.Workers) error) []jobs.Registration {
		return []jobs.Registration{
			{App: "mail", Jobs: &jobs.Jobs{Workers: register}},
			{App: "empty"},
			{App: "reports", Jobs: &jobs.Jobs{Queues: map[string]int{"reports": 1}}},
			{App: "billing", Jobs: &jobs.Jobs{Workers: second}},
		}
	}
	for name, second := range map[string]func(*river.Workers) error{"safe": both, "panic": panicking} {
		err := jobs.Check(apps(second))
		if err == nil {
			t.Fatalf("%s: duplicate kind accepted", name)
		}
		for _, want := range []string{"app billing workers", `"cicadel_ping"`, "already registered by app mail"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: %q lacks %q", name, err, want)
			}
		}
		if _, err := jobs.Config(apps(second), jobs.Options{}); err == nil || !strings.Contains(err.Error(), "already registered by app mail") {
			t.Errorf("%s: Config: %v", name, err)
		}
	}
	distinct := apps(func(w *river.Workers) error { return river.AddWorkerSafely(w, otherWorker{}) })
	if err := jobs.Check(distinct); err != nil {
		t.Fatal(err)
	}
	selfClash := []jobs.Registration{{App: "solo", Jobs: &jobs.Jobs{Workers: func(w *river.Workers) error {
		if err := register(w); err != nil {
			return err
		}
		return register(w)
	}}}}
	if err := jobs.Check(selfClash); err == nil || strings.Contains(err.Error(), "already registered by app") {
		t.Fatalf("self clash: %v", err)
	}
	invalid := []jobs.Registration{{App: "bad", Jobs: &jobs.Jobs{Queues: map[string]int{"Bad": 1}}}}
	if err := jobs.Check(invalid); err == nil || !strings.Contains(err.Error(), "app bad jobs") {
		t.Fatalf("invalid declaration: %v", err)
	}
}

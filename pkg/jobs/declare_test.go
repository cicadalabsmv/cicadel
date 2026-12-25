package jobs_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/jobs"
	"github.com/riverqueue/river"
	"gorm.io/gorm"
)

type pingArgs struct {
	Mode string `json:"mode"`
}

func (pingArgs) Kind() string { return "cicadel_ping" }

type pingWorker struct {
	river.WorkerDefaults[pingArgs]
}

func (pingWorker) Work(ctx context.Context, job *river.Job[pingArgs]) error {
	switch job.Args.Mode {
	case "error":
		return errors.New("ping failed")
	case "panic":
		panic("ping panicked")
	}
	return nil
}

func register(w *river.Workers) error { return river.AddWorkerSafely(w, pingWorker{}) }

func newPing() (river.JobArgs, *river.InsertOpts) { return pingArgs{}, nil }

func TestValidateJobs(t *testing.T) {
	daily := jobs.MustCron("0 3 * * *")
	cases := map[string]jobs.Jobs{
		"invalid queue name":       {Workers: register, Queues: map[string]int{"Mail": 2}},
		"max workers":              {Workers: register, Queues: map[string]int{"mail": 0}},
		"between 1 and 10000":      {Workers: register, Queues: map[string]int{"mail": 10_001}},
		"must be a lowercase":      {Workers: register, Periodic: []jobs.Periodic{{ID: "Bad ID", Schedule: daily, Job: newPing}}},
		"duplicate periodic":       {Workers: register, Periodic: []jobs.Periodic{{ID: "a", Schedule: daily, Job: newPing}, {ID: "a", Schedule: daily, Job: newPing}}},
		"requires Schedule":        {Workers: register, Periodic: []jobs.Periodic{{ID: "a", Job: newPing}}},
		"periodic jobs require Wo": {Periodic: []jobs.Periodic{{ID: "a", Schedule: daily, Job: newPing}}},
	}
	for want, declaration := range cases {
		if err := declaration.Validate(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v", want, err)
		}
	}
	valid := jobs.Jobs{Workers: register, Queues: map[string]int{"mail": 5, "bulk-import": 1}, Periodic: []jobs.Periodic{{ID: "cleanup", Schedule: jobs.Every(time.Hour), Job: newPing}}}
	if err := valid.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestParseQueuesAndCron(t *testing.T) {
	queues, err := jobs.ParseQueues(" default=20, mail=5 ")
	if err != nil || queues["default"] != 20 || queues["mail"] != 5 || len(queues) != 2 {
		t.Fatal(queues, err)
	}
	for _, bad := range []string{"mail", "mail=x", "mail=0", "Mail=1", "mail=1,mail=2"} {
		if _, err := jobs.ParseQueues(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	schedule, err := jobs.Cron("30 * * * *")
	if err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 1, 1, 10, 31, 0, 0, time.UTC)
	if next := schedule.Next(from); !next.Equal(time.Date(2026, 1, 1, 11, 30, 0, 0, time.UTC)) {
		t.Fatal(next)
	}
	daily := jobs.MustCron("0 3 * * *")
	local := time.FixedZone("UTC-8", -8*3600)
	if next := daily.Next(time.Date(2026, 1, 1, 0, 0, 0, 0, local)); !next.Equal(time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)) {
		t.Fatal("cron not evaluated in UTC:", next)
	}
	zoned := jobs.MustCron("CRON_TZ=Asia/Karachi 0 3 * * *")
	if next := zoned.Next(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)); !next.Equal(time.Date(2026, 1, 1, 22, 0, 0, 0, time.UTC)) {
		t.Fatal("CRON_TZ ignored:", next)
	}
	if _, err := jobs.Cron("61 * * * *"); err == nil {
		t.Fatal("accepted invalid cron")
	}
}

func TestConfigMergesApps(t *testing.T) {
	apps := []jobs.Registration{
		{App: "billing", Jobs: &jobs.Jobs{Workers: register, Queues: map[string]int{"mail": 2}, Periodic: []jobs.Periodic{{ID: "invoices", Schedule: jobs.MustCron("@daily"), Job: newPing, RunOnStart: true}}}},
		{App: "web"},
		{App: "notify", Jobs: &jobs.Jobs{Queues: map[string]int{"mail": 5}, Periodic: nil}},
	}
	config, err := jobs.Config(apps, jobs.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if config.Queues["mail"].MaxWorkers != 5 || config.Queues[river.QueueDefault].MaxWorkers != jobs.DefaultMaxWorkers || len(config.PeriodicJobs) != 1 {
		t.Fatal(config.Queues, config.PeriodicJobs)
	}
	config, err = jobs.Config(apps, jobs.Options{Queues: map[string]int{"mail": 1, "default": 30}})
	if err != nil || config.Queues["mail"].MaxWorkers != 1 || config.Queues["default"].MaxWorkers != 30 {
		t.Fatal(config.Queues, err)
	}
	if _, err := jobs.Config(apps, jobs.Options{Queues: map[string]int{"maill": 1}}); err == nil || !strings.Contains(err.Error(), "not declared") {
		t.Fatal(err)
	}
	if _, err := jobs.Config(apps[1:2], jobs.Options{}); err == nil || !strings.Contains(err.Error(), "no installed app declares job workers") {
		t.Fatal(err)
	}
	failing := []jobs.Registration{{App: "a", Jobs: &jobs.Jobs{Workers: func(*river.Workers) error { return errors.New("boom") }}}}
	if _, err := jobs.Config(failing, jobs.Options{}); err == nil || !strings.Contains(err.Error(), "app a workers: boom") {
		t.Fatal(err)
	}
}

// TestReportReceivesErrorsAndPanics runs jobs.Run against PostgreSQL and
// checks that the error hook observes a returned error and a panic.
func TestReportReceivesErrorsAndPanics(t *testing.T) {
	db := postgres.New(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if err := jobs.Migrate(ctx, db.SQL); err != nil {
		t.Fatal(err)
	}
	failures := make(chan jobs.Failure, 4)
	config, err := jobs.Config([]jobs.Registration{{App: "ping", Jobs: &jobs.Jobs{Workers: register}}}, jobs.Options{
		Report:          func(_ context.Context, f jobs.Failure) { failures <- f },
		ShutdownTimeout: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	config.FetchCooldown, config.FetchPollInterval = 10*time.Millisecond, 50*time.Millisecond
	if err := database.Atomic(ctx, db.DB, func(tx *gorm.DB) error {
		for _, mode := range []string{"error", "panic"} {
			if _, err := jobs.Enqueue(ctx, tx, pingArgs{Mode: mode}, &river.InsertOpts{MaxAttempts: 1}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := jobs.Enqueue(ctx, db.DB, pingArgs{}, nil); err == nil {
		t.Fatal("enqueued outside a transaction")
	}
	runCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- jobs.Run(runCtx, db.URL, config) }()
	got := map[string]jobs.Failure{}
	for len(got) < 2 {
		select {
		case f := <-failures:
			var args pingArgs
			if f.Job == nil || f.Job.Kind != "cicadel_ping" {
				t.Fatalf("failure without job: %+v", f)
			}
			if f.Err != nil {
				args.Mode = "error"
			} else {
				args.Mode = "panic"
			}
			got[args.Mode] = f
		case err := <-done:
			t.Fatalf("worker stopped early: %v", err)
		case <-ctx.Done():
			t.Fatal("no failures reported")
		}
	}
	stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got["error"].Err == nil || got["error"].Err.Error() != "ping failed" {
		t.Fatal(got["error"])
	}
	if got["panic"].Panic != "ping panicked" || !strings.Contains(got["panic"].Stack, "Work") {
		t.Fatal(got["panic"])
	}
}

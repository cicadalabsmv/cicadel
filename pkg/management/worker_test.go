package management_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/jobs"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/pkg/signing"
	"github.com/riverqueue/river"
	"gorm.io/gorm"
)

type noteArgs struct {
	Text string `json:"text"`
}

func (noteArgs) Kind() string { return "management_note" }

type noteWorker struct {
	river.WorkerDefaults[noteArgs]
	done chan<- string
}

func (w noteWorker) Work(ctx context.Context, job *river.Job[noteArgs]) error {
	// Jobs run with the application's context, as requests do.
	if _, err := signing.For(ctx, "notes"); err != nil {
		return err
	}
	w.done <- job.Args.Text
	return nil
}

func notesApp(done chan<- string) cicadel.App {
	return cicadel.App{Name: "notes", Jobs: &jobs.Jobs{
		Workers: func(w *river.Workers) error { return river.AddWorkerSafely(w, noteWorker{done: done}) },
		Queues:  map[string]int{"notes": 2},
		Periodic: []jobs.Periodic{{ID: "digest", Schedule: jobs.MustCron("@hourly"), RunOnStart: true, Job: func() (river.JobArgs, *river.InsertOpts) {
			return noteArgs{Text: "periodic"}, &river.InsertOpts{Queue: "notes"}
		}}},
	}}
}

func TestWorkerCommandRunsCommittedJobs(t *testing.T) {
	db := postgres.New(t)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	s := apptest.Settings()
	s.DatabaseURL = db.URL
	s.ShutdownTimeout = 2 * time.Second
	done := make(chan string, 8)
	app, err := cicadel.New(s, []cicadel.App{notesApp(done)})
	if err != nil {
		t.Fatal(err)
	}
	m := management.Manager{App: app, DB: db.DB, Jobs: jobs.Options{Logger: slog.New(slog.DiscardHandler)}}
	if err := m.Run(ctx, []string{"migrate"}); err != nil {
		t.Fatal(err)
	}
	rollback := errors.New("rollback")
	if err := database.Atomic(ctx, db.DB, func(tx *gorm.DB) error {
		if _, err := jobs.Enqueue(ctx, tx, noteArgs{Text: "discarded"}, nil); err != nil {
			return err
		}
		return rollback
	}); !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	if err := database.Atomic(ctx, db.DB, func(tx *gorm.DB) error {
		_, err := jobs.Enqueue(ctx, tx, noteArgs{Text: "committed"}, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if queued := apptest.Enqueued[noteArgs](t, db.DB); len(queued) != 1 || queued[0].Args.Text != "committed" {
		t.Fatalf("enqueued %+v", queued)
	}
	runCtx, stop := context.WithCancel(ctx)
	result := make(chan error, 1)
	go func() { result <- m.Run(runCtx, []string{"worker"}) }()
	seen := map[string]bool{}
	for !seen["committed"] || !seen["periodic"] {
		select {
		case text := <-done:
			seen[text] = true
		case err := <-result:
			t.Fatalf("worker exited: %v", err)
		case <-ctx.Done():
			t.Fatalf("worked %v before the deadline", seen)
		}
	}
	stop()
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	if seen["discarded"] {
		t.Fatal("rolled-back job ran")
	}
	var count int64
	if err := db.DB.Raw("SELECT count(*) FROM river_job WHERE args->>'text' = 'discarded'").Scan(&count).Error; err != nil || count != 0 {
		t.Fatal(count, err)
	}
}

func TestRunJobsTestBackend(t *testing.T) {
	db := postgres.New(t)
	ctx := t.Context()
	if err := jobs.Migrate(ctx, db.SQL); err != nil {
		t.Fatal(err)
	}
	done := make(chan string, 4)
	s := apptest.Settings()
	app := apptest.New(t, s, []cicadel.App{notesApp(done)})
	if events := apptest.RunWorkers(t, app, db.URL, jobs.Options{}); len(events) != 0 {
		t.Fatal(events)
	}
	if err := database.Atomic(ctx, db.DB, func(tx *gorm.DB) error {
		for _, text := range []string{"a", "b"} {
			if _, err := jobs.Enqueue(ctx, tx, noteArgs{Text: text}, &river.InsertOpts{Queue: "notes", Priority: 1}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	queued := apptest.Enqueued[noteArgs](t, db.DB)
	if len(queued) != 2 || queued[0].Queue != "notes" || queued[0].Priority != 1 {
		t.Fatalf("enqueued %+v", queued)
	}
	events := apptest.RunWorkers(t, app, db.URL, jobs.Options{})
	if len(events) != 2 || events[0].Kind != river.EventKindJobCompleted || events[1].Kind != river.EventKindJobCompleted {
		t.Fatal(events)
	}
	if len(apptest.Enqueued[noteArgs](t, db.DB)) != 0 {
		t.Fatal("jobs remain")
	}
}

func TestWorkerRequiresDeclaredWorkers(t *testing.T) {
	s := apptest.Settings()
	app, err := cicadel.New(s, []cicadel.App{{Name: "plain"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := (management.Manager{App: app}).Run(t.Context(), []string{"worker"}); err == nil {
		t.Fatal("worker ran without a database")
	}
	db := postgres.New(t)
	s.DatabaseURL = db.URL
	app, err = cicadel.New(s, []cicadel.App{{Name: "plain"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := (management.Manager{App: app, DB: db.DB}).Run(t.Context(), []string{"worker"}); err == nil || err.Error() != "no installed app declares job workers" {
		t.Fatal(err)
	}
}

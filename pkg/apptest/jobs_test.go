package apptest_test

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"sync"
	"testing"

	"github.com/alexedwards/scs/v2/memstore"
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/jobs"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"gorm.io/gorm"
)

type welcomeArgs struct {
	Email string `json:"email"`
}

func (welcomeArgs) Kind() string { return "apptest_welcome" }

type welcomeWorker struct {
	river.WorkerDefaults[welcomeArgs]
	mu   sync.Mutex
	sent []string
	fail bool
}

func (w *welcomeWorker) Work(ctx context.Context, job *river.Job[welcomeArgs]) error {
	if w.fail {
		return errors.New("mail server down")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.sent = append(w.sent, job.Args.Email)
	return nil
}

func TestEnqueuedAndRunJobs(t *testing.T) {
	fixture := postgres.New(t)
	if err := jobs.Migrate(t.Context(), fixture.SQL); err != nil {
		t.Fatal(err)
	}
	producer, err := jobs.NewProducer(fixture.SQL)
	if err != nil {
		t.Fatal(err)
	}
	store := memstore.NewWithCleanupInterval(0)
	sessions := security.NewSessions(store, true)
	app := apptest.New(t, apptest.Settings(), []cicadel.App{{Name: "signup", Routes: []urls.Route{
		urls.Path("GET", "/signup", "signup", func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`<form method="post"><input type="hidden" name="csrf_token" value="` + sessions.CSRFToken(r.Context()) + `"></form>`))
		}),
		urls.Path("POST", "/signup", "signup-post", func(w http.ResponseWriter, r *http.Request) {
			err := fixture.DB.WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
				if err := jobs.InsertTx(r.Context(), producer, tx, welcomeArgs{Email: r.PostForm.Get("email")}, nil); err != nil {
					return err
				}
				if r.PostForm.Get("email") == "rollback@example.com" {
					return errors.New("rolled back")
				}
				return nil
			})
			if err != nil {
				http.Error(w, err.Error(), 422)
				return
			}
			w.WriteHeader(201)
		}),
	}}}, sessions.LoadAndSave, sessions.CSRF)
	client := apptest.NewClient(app)

	if got := apptest.EnqueuedJobs[welcomeArgs](t, fixture.SQL); len(got) != 0 {
		t.Fatalf("unexpected jobs: %v", got)
	}
	client.SubmitForm(t, "/signup", "/signup", url.Values{"email": {"ada@example.com"}}).Status(t, 201)
	client.SubmitForm(t, "/signup", "/signup", url.Values{"email": {"rollback@example.com"}}).Status(t, 422)
	client.SubmitForm(t, "/signup", "/signup", url.Values{"email": {"grace@example.com"}}).Status(t, 201)

	enqueued := apptest.EnqueuedJobs[welcomeArgs](t, fixture.SQL)
	if len(enqueued) != 2 || enqueued[0].Args.Email != "ada@example.com" || enqueued[1].Args.Email != "grace@example.com" {
		t.Fatalf("enqueued = %+v", enqueued)
	}

	worker := &welcomeWorker{}
	done := apptest.RunJobs(t, fixture.SQL, worker)
	if len(done) != 2 || done[0].State != rivertype.JobStateCompleted || done[1].State != rivertype.JobStateCompleted {
		t.Fatalf("worked = %+v", done)
	}
	if len(worker.sent) != 2 || worker.sent[0] != "ada@example.com" || worker.sent[1] != "grace@example.com" {
		t.Fatalf("sent = %v", worker.sent)
	}
	if got := apptest.EnqueuedJobs[welcomeArgs](t, fixture.SQL); len(got) != 0 {
		t.Fatalf("completed jobs still waiting: %+v", got)
	}
	if again := apptest.RunJobs(t, fixture.SQL, worker); len(again) != 0 || len(worker.sent) != 2 {
		t.Fatalf("completed jobs ran twice: %v", worker.sent)
	}

	// A failing worker is reported and leaves the job waiting for a retry.
	client.SubmitForm(t, "/signup", "/signup", url.Values{"email": {"linus@example.com"}}).Status(t, 201)
	spy := &errorSpy{TB: t}
	failed := apptest.RunJobs(spy, fixture.SQL, &welcomeWorker{fail: true})
	if spy.errors != 1 || len(failed) != 1 || failed[0].State == rivertype.JobStateCompleted || len(failed[0].Errors) != 1 {
		t.Fatalf("errors=%d failed=%+v", spy.errors, failed)
	}
	if got := apptest.EnqueuedJobs[welcomeArgs](t, fixture.SQL); len(got) != 1 || got[0].Attempt != 1 {
		t.Fatalf("failed job not waiting for a retry: %+v", got)
	}
}

// errorSpy counts Errorf calls without failing the enclosing test.
type errorSpy struct {
	testing.TB
	errors int
}

func (s *errorSpy) Errorf(string, ...any) { s.errors++ }
func (s *errorSpy) Helper()               {}

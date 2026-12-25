package jobs

import (
	"context"
	"errors"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"gorm.io/gorm"
	"os"
	"testing"
	"time"
)

type testArgs struct {
	Message string `json:"message"`
}

func (testArgs) Kind() string { return "cicadel_test_job" }

type testWorker struct {
	river.WorkerDefaults[testArgs]
	done chan string
}

func (w *testWorker) Work(ctx context.Context, job *river.Job[testArgs]) error {
	w.done <- job.Args.Message
	return nil
}
func TestTransactionalJobs(t *testing.T) {
	dsn := os.Getenv("CICADEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	s := settings.Defaults()
	s.DatabaseURL = dsn
	db, e := database.Open(ctx, s)
	if e != nil {
		t.Fatal(e)
	}
	sqlDB, _ := db.DB()
	defer sqlDB.Close()
	if e = Migrate(ctx, sqlDB); e != nil {
		t.Fatal(e)
	}
	sqlDB.Exec("DELETE FROM river_job WHERE kind='cicadel_test_job'")
	defer sqlDB.Exec("DELETE FROM river_job WHERE kind='cicadel_test_job'")
	producer, e := NewProducer(sqlDB)
	if e != nil {
		t.Fatal(e)
	}
	rollback := errors.New("rollback")
	e = db.Transaction(func(tx *gorm.DB) error {
		if e := InsertTx(ctx, producer, tx, testArgs{"discarded"}, nil); e != nil {
			return e
		}
		return rollback
	})
	if !errors.Is(e, rollback) {
		t.Fatal(e)
	}
	var count int
	sqlDB.QueryRow("SELECT count(*) FROM river_job WHERE kind='cicadel_test_job'").Scan(&count)
	if count != 0 {
		t.Fatal("job escaped rollback")
	}
	if e = InsertTx(ctx, producer, db, testArgs{}, nil); e == nil {
		t.Fatal("nontransactional insert accepted")
	}
	if e = db.Transaction(func(tx *gorm.DB) error { return InsertTx(ctx, producer, tx, testArgs{"committed"}, nil) }); e != nil {
		t.Fatal(e)
	}
	pool, e := pgxpool.New(ctx, dsn)
	if e != nil {
		t.Fatal(e)
	}
	defer pool.Close()
	workers := river.NewWorkers()
	worker := &testWorker{done: make(chan string, 1)}
	river.AddWorker(workers, worker)
	client, e := NewWorker(pool, workers, 1)
	if e != nil {
		t.Fatal(e)
	}
	if e = client.Start(ctx); e != nil {
		t.Fatal(e)
	}
	defer func() {
		stop, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		if e := client.Stop(stop); e != nil {
			t.Error(e)
		}
	}()
	select {
	case message := <-worker.done:
		if message != "committed" {
			t.Fatal(message)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

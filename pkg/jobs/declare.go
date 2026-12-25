package jobs

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverdatabasesql"
	"github.com/riverqueue/river/rivertype"
	"github.com/robfig/cron/v3"
	"gorm.io/gorm"
)

// DefaultMaxWorkers is the concurrency of a queue no app or setting sizes.
const DefaultMaxWorkers = 10

// maxWorkers mirrors River's per-queue limit.
const maxWorkers = 10_000

// QueuesEnv overrides queue concurrency at deployment, for example
// "default=20,mail=5". It may only size queues that apps declare.
const QueuesEnv = "CICADEL_JOBS_QUEUES"

var queueName = regexp.MustCompile(`^[a-z0-9]+(?:[_-][a-z0-9]+)*$`)
var periodicID = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,99}$`)

// Jobs declares one app's background work. Assign it to cicadel.App.Jobs; the
// worker command runs every installed app's workers in one River client.
type Jobs struct {
	// Workers registers the app's workers, usually with river.AddWorkerSafely.
	// It must only register: it is called each time a worker client is built.
	Workers func(*river.Workers) error
	// Periodic jobs are inserted by the elected leader among running workers.
	Periodic []Periodic
	// Queues names the queues the app's jobs use, with their maximum
	// concurrent workers. The default queue is always worked. When apps share
	// a queue the largest size applies; QueuesEnv overrides it.
	Queues map[string]int
}

// Periodic schedules a job. Schedules use Every or Cron.
type Periodic struct {
	// ID identifies the schedule within its app: a lowercase identifier.
	// River tracks it as "<app>.<ID>", so keep it stable across deploys.
	ID       string
	Schedule river.PeriodicSchedule
	// Job builds the job to insert; it must not block. Returning nil args
	// skips that run.
	Job        func() (river.JobArgs, *river.InsertOpts)
	RunOnStart bool
}

// Every schedules a periodic job at a fixed interval, at least one second.
func Every(interval time.Duration) river.PeriodicSchedule { return river.PeriodicInterval(interval) }

// Cron parses a standard five-field cron expression ("30 * * * *") or a
// descriptor such as "@hourly" or "@every 15m", evaluated in UTC unless the
// expression starts with CRON_TZ=Area/City.
func Cron(expression string) (river.PeriodicSchedule, error) {
	schedule, err := cron.ParseStandard(expression)
	if err != nil {
		return nil, fmt.Errorf("invalid cron expression %q: %w", expression, err)
	}
	// Evaluate in UTC rather than the worker host's local zone, so every
	// worker agrees; CRON_TZ= sets an explicit zone.
	if spec, ok := schedule.(*cron.SpecSchedule); ok && spec.Location == time.Local {
		spec.Location = time.UTC
	}
	return schedule, nil
}

// MustCron is Cron for package-level declarations; it panics on an invalid
// expression.
func MustCron(expression string) river.PeriodicSchedule {
	schedule, err := Cron(expression)
	if err != nil {
		panic(err)
	}
	return schedule
}

// Validate checks queue names, sizes and periodic declarations without
// calling Workers.
func (j *Jobs) Validate() error {
	if j == nil {
		return nil
	}
	if j.Workers == nil && len(j.Periodic) > 0 {
		return fmt.Errorf("periodic jobs require Workers")
	}
	for name, size := range j.Queues {
		if err := validateQueue(name, size); err != nil {
			return err
		}
	}
	seen := map[string]bool{}
	for _, p := range j.Periodic {
		if !periodicID.MatchString(p.ID) {
			return fmt.Errorf("periodic job ID %q must be a lowercase identifier", p.ID)
		}
		if seen[p.ID] {
			return fmt.Errorf("duplicate periodic job %q", p.ID)
		}
		seen[p.ID] = true
		if p.Schedule == nil || p.Job == nil {
			return fmt.Errorf("periodic job %q requires Schedule and Job", p.ID)
		}
	}
	return nil
}

func validateQueue(name string, size int) error {
	if len(name) > 128 || !queueName.MatchString(name) {
		return fmt.Errorf("invalid queue name %q: use lowercase letters, digits, - or _", name)
	}
	if size < 1 || size > maxWorkers {
		return fmt.Errorf("queue %s: max workers must be between 1 and %d", name, maxWorkers)
	}
	return nil
}

// ParseQueues parses QueuesEnv's "name=workers,..." format.
func ParseQueues(value string) (map[string]int, error) {
	queues := map[string]int{}
	if strings.TrimSpace(value) == "" {
		return queues, nil
	}
	for _, part := range strings.Split(value, ",") {
		name, size, ok := strings.Cut(strings.TrimSpace(part), "=")
		n, err := strconv.Atoi(size)
		if !ok || err != nil {
			return nil, fmt.Errorf("%s: entries must be QUEUE=WORKERS", QueuesEnv)
		}
		if _, dup := queues[name]; dup {
			return nil, fmt.Errorf("%s: duplicate queue %q", QueuesEnv, name)
		}
		if err := validateQueue(name, n); err != nil {
			return nil, fmt.Errorf("%s: %w", QueuesEnv, err)
		}
		queues[name] = n
	}
	return queues, nil
}

// Registration is one app's declaration, in dependency order.
type Registration struct {
	App  string
	Jobs *Jobs
}

// Failure is one failed job attempt: an error, or a panic with its stack.
type Failure struct {
	Job   *rivertype.JobRow
	Err   error
	Panic any
	Stack string
}

// Options configure a worker client.
type Options struct {
	// Queues overrides queue sizes, usually parsed from QueuesEnv. Each name
	// must be a queue an app declares, or "default".
	Queues map[string]int
	// Report observes every failed attempt and panic, for error tracking.
	// River still retries the job. It runs on the worker goroutine, so it must
	// be quick, safe for concurrent use and must not panic.
	Report func(context.Context, Failure)
	// Context derives each job's context; cicadel.Application supplies its
	// Context so jobs emit events and use signing like requests do.
	Context func(context.Context) context.Context
	// Middleware is appended to River's global middleware, inside the
	// context middleware, for example otelriver.NewMiddleware for tracing.
	Middleware []rivertype.Middleware
	Logger     *slog.Logger
	// ShutdownTimeout bounds how long Stop lets running jobs finish before
	// their contexts are cancelled.
	ShutdownTimeout time.Duration
}

// Check registers every app's workers into one bundle, as Config does, and
// reports a job kind registered by two apps, naming both, or a Workers
// function that fails or panics. It does not connect to the database.
func Check(apps []Registration) error {
	workers := river.NewWorkers()
	for _, a := range apps {
		if a.Jobs == nil {
			continue
		}
		if err := a.Jobs.Validate(); err != nil {
			return fmt.Errorf("app %s jobs: %w", a.App, err)
		}
		if a.Jobs.Workers == nil {
			continue
		}
		if err := register(workers, a); err != nil {
			return ownerError(apps, a, err)
		}
	}
	return nil
}

// register calls one app's Workers, turning a panic (river.AddWorker panics
// on a duplicate kind) into an error.
func register(workers *river.Workers, a Registration) (err error) {
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("panic: %v", v)
		}
	}()
	return a.Jobs.Workers(workers)
}

// ownerError explains a failed registration. When the app's workers register
// alone but clash with an earlier app's, it names that app as the kind's owner.
func ownerError(apps []Registration, failed Registration, cause error) error {
	if register(river.NewWorkers(), failed) == nil {
		for _, earlier := range apps {
			if earlier.App == failed.App {
				break
			}
			if earlier.Jobs == nil || earlier.Jobs.Workers == nil {
				continue
			}
			pair := river.NewWorkers()
			if register(pair, earlier) == nil && register(pair, failed) != nil {
				return fmt.Errorf("app %s workers: %w (already registered by app %s)", failed.App, cause, earlier.App)
			}
		}
	}
	return fmt.Errorf("app %s workers: %w", failed.App, cause)
}

// Config builds one River configuration for the installed apps' workers.
// It fails when no app registers a worker.
func Config(apps []Registration, o Options) (*river.Config, error) {
	workers := river.NewWorkers()
	queues := map[string]int{}
	var periodic []*river.PeriodicJob
	registered := false
	for _, a := range apps {
		j := a.Jobs
		if j == nil {
			continue
		}
		if err := j.Validate(); err != nil {
			return nil, fmt.Errorf("app %s jobs: %w", a.App, err)
		}
		if j.Workers != nil {
			registered = true
			if err := register(workers, a); err != nil {
				return nil, ownerError(apps, a, err)
			}
		}
		for name, size := range j.Queues {
			queues[name] = max(size, queues[name])
		}
		for _, p := range j.Periodic {
			periodic = append(periodic, river.NewPeriodicJob(p.Schedule, p.Job, &river.PeriodicJobOpts{ID: a.App + "." + p.ID, RunOnStart: p.RunOnStart}))
		}
	}
	if !registered {
		return nil, fmt.Errorf("no installed app declares job workers")
	}
	if queues[river.QueueDefault] == 0 {
		queues[river.QueueDefault] = DefaultMaxWorkers
	}
	names := make([]string, 0, len(o.Queues))
	for name := range o.Queues {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if _, declared := queues[name]; !declared {
			return nil, fmt.Errorf("queue %q is not declared by an installed app", name)
		}
		if err := validateQueue(name, o.Queues[name]); err != nil {
			return nil, err
		}
		queues[name] = o.Queues[name]
	}
	config := &river.Config{Workers: workers, PeriodicJobs: periodic, Queues: map[string]river.QueueConfig{}, Logger: o.Logger, SoftStopTimeout: o.ShutdownTimeout}
	for name, size := range queues {
		config.Queues[name] = river.QueueConfig{MaxWorkers: size}
	}
	if o.Report != nil {
		config.ErrorHandler = reporter(o.Report)
	}
	if o.Context != nil {
		derive := o.Context
		config.Middleware = []rivertype.Middleware{river.WorkerMiddlewareFunc(func(ctx context.Context, _ *rivertype.JobRow, next func(context.Context) error) error {
			return next(derive(ctx))
		})}
	}
	config.Middleware = append(config.Middleware, o.Middleware...)
	return config, nil
}

type reporter func(context.Context, Failure)

func (r reporter) HandleError(ctx context.Context, job *rivertype.JobRow, err error) *river.ErrorHandlerResult {
	r(ctx, Failure{Job: job, Err: err})
	return nil
}

func (r reporter) HandlePanic(ctx context.Context, job *rivertype.JobRow, value any, stack string) *river.ErrorHandlerResult {
	r(ctx, Failure{Job: job, Panic: value, Stack: stack})
	return nil
}

var inserter = sync.OnceValues(func() (*river.Client[*sql.Tx], error) {
	// A nil pool gives an insert-only client: only the *Tx methods work.
	return river.NewClient(riverdatabasesql.New(nil), &river.Config{})
})

// Enqueue inserts a job in the GORM transaction tx, usually inside
// database.Atomic. The job becomes visible to workers only when the
// transaction commits and disappears if it rolls back, so a worker never sees
// a job for data that was not saved. It returns an error outside a transaction.
func Enqueue(ctx context.Context, tx *gorm.DB, args river.JobArgs, opts *river.InsertOpts) (*rivertype.JobInsertResult, error) {
	client, err := inserter()
	if err != nil {
		return nil, err
	}
	sqlTx, ok := activeTx(tx)
	if !ok {
		return nil, fmt.Errorf("jobs.Enqueue requires an active GORM database/sql transaction")
	}
	return client.InsertTx(ctx, sqlTx, args, opts)
}

func activeTx(tx *gorm.DB) (*sql.Tx, bool) {
	if tx == nil || tx.Statement == nil {
		return nil, false
	}
	sqlTx, ok := tx.Statement.ConnPool.(*sql.Tx)
	return sqlTx, ok && sqlTx != nil
}

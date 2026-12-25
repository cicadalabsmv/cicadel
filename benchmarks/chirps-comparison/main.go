package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/pprof"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/api"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/observability"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"gorm.io/gorm"
)

// Author represents a chirp author stored in PostgreSQL.
type Author struct {
	ID        int64     `gorm:"primaryKey"`
	Name      string    `gorm:"not null"`
	Username  string    `gorm:"not null;uniqueIndex"`
	CreatedAt time.Time `gorm:"not null"`
}

func (Author) TableName() string { return "authors" }

// Chirp represents a short social message belonging to an Author.
type Chirp struct {
	ID        int64     `gorm:"primaryKey"`
	AuthorID  int64     `gorm:"not null;index"`
	Author    Author    `gorm:"foreignKey:AuthorID"`
	Body      string    `gorm:"not null"`
	CreatedAt time.Time `gorm:"not null"`
	UpdatedAt time.Time `gorm:"not null"`
}

func (Chirp) TableName() string { return "chirps" }

// AuthorOutput is the projected JSON DTO for nested authors.
type AuthorOutput struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Username string `json:"username"`
}

// ChirpInput is the write DTO required by api.RegisterResource.
type ChirpInput struct {
	AuthorID int64  `json:"author_id" api:"required,min=1"`
	Body     string `json:"body" api:"required,min=1,max=280"`
}

// ChirpOutput is the projected JSON DTO returned by list and detail endpoints.
type ChirpOutput struct {
	ID        int64        `json:"id"`
	Body      string       `json:"body"`
	Author    AuthorOutput `json:"author"`
	CreatedAt time.Time    `json:"created_at"`
	UpdatedAt time.Time    `json:"updated_at"`
}

var benchCursorKey = []byte("cicadel-chirps-benchmark-cursor-key-32bytes!")

func main() {
	seedOnly := flag.Bool("seed", false, "create schema and idempotently seed 10 authors and 200 chirps, then exit")
	flag.Parse()

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	if err := run(ctx, *seedOnly); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, seedOnly bool) error {
	defaults := settings.Defaults()
	defaults.Address = "127.0.0.1:8080"
	defaults.ContentSecurityPolicy = settings.DefaultContentSecurityPolicy
	defaults.SecureRedirect = false
	defaults.HSTSSeconds = 0

	s, err := settings.Load(defaults)
	if err != nil {
		return fmt.Errorf("load settings: %w", err)
	}

	db, err := database.Open(ctx, s)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	pool, err := db.DB()
	if err != nil {
		return err
	}
	defer pool.Close()

	if seedOnly {
		if err := seedDatabase(ctx, db); err != nil {
			return err
		}
		fmt.Println("seeded 10 authors and 200 chirps")
		return nil
	}

	if strings.EqualFold(os.Getenv("BENCH_PREPARE_STMT"), "true") || os.Getenv("BENCH_PREPARE_STMT") == "1" {
		db = db.Session(&gorm.Session{PrepareStmt: true})
	}

	authorLoad := strings.ToLower(strings.TrimSpace(os.Getenv("BENCH_AUTHOR_LOAD")))
	if authorLoad == "" {
		authorLoad = "preload"
	}
	if authorLoad != "preload" && authorLoad != "joins" {
		return fmt.Errorf("BENCH_AUTHOR_LOAD must be preload or joins, got %q", authorLoad)
	}

	reg := api.NewRegistry()
	resource := api.Resource[Chirp, ChirpInput, ChirpOutput]{
		DB: db,
		Scope: func(_ *http.Request, q *gorm.DB) *gorm.DB {
			if authorLoad == "joins" {
				return q.Joins("Author")
			}
			return q.Preload("Author")
		},
		Projection: api.Projection[Chirp, ChirpOutput]{
			Map: func(c Chirp) ChirpOutput {
				return ChirpOutput{
					ID:   c.ID,
					Body: c.Body,
					Author: AuthorOutput{
						ID:       c.Author.ID,
						Name:     c.Author.Name,
						Username: c.Author.Username,
					},
					CreatedAt: api.UTC(c.CreatedAt),
					UpdatedAt: api.UTC(c.UpdatedAt),
				}
			},
		},
		Apply: func(c *Chirp, in ChirpInput, partial bool) error {
			if !partial || in.AuthorID != 0 {
				c.AuthorID = in.AuthorID
			}
			if !partial || in.Body != "" {
				c.Body = in.Body
			}
			now := time.Now().UTC()
			if c.CreatedAt.IsZero() {
				c.CreatedAt = now
			}
			c.UpdatedAt = now
			return nil
		},
		Prefix: "/api/v1/",
		Name:   "chirps",
		Public: true,
		List: api.ListOptions{
			Ordering:    map[string]string{"id": "id", "created_at": "created_at"},
			PageSize:    20,
			MaxPageSize: 100,
			CursorKey:   benchCursorKey,
		},
	}
	if err := api.RegisterResource(reg, resource); err != nil {
		return fmt.Errorf("register chirps resource: %w", err)
	}

	var mw []cicadel.Middleware
	logMode := strings.ToLower(strings.TrimSpace(os.Getenv("BENCH_REQUEST_LOG")))
	switch logMode {
	case "", "off":
		// Silence startup/request noise on the hot path; startup info still prints explicitly below.
		slog.SetDefault(slog.New(slog.DiscardHandler))
	case "discard":
		logs, err := observability.NewLogger(observability.Logging{Output: io.Discard, Format: "json"})
		if err != nil {
			return err
		}
		slog.SetDefault(logs)
		mw = append(mw, observability.Middleware(logs, nil))
	case "stderr":
		logs, err := observability.NewLogger(observability.Logging{Output: os.Stderr, Format: "json"})
		if err != nil {
			return err
		}
		slog.SetDefault(logs)
		mw = append(mw, observability.Middleware(logs, nil))
	default:
		return fmt.Errorf("BENCH_REQUEST_LOG must be off, discard, or stderr, got %q", logMode)
	}

	app, err := cicadel.New(s, []cicadel.App{{
		Name:   "chirps",
		Routes: reg.AppRoutes(),
		Models: []cicadel.Model{
			cicadel.ModelOf[Author]("author", "authors"),
			cicadel.ModelOf[Chirp]("chirp", "chirps"),
		},
	}}, mw...)
	if err != nil {
		return fmt.Errorf("create application: %w", err)
	}

	if os.Getenv("BENCH_PPROF") == "1" {
		pprofAddr := os.Getenv("BENCH_PPROF_ADDR")
		if pprofAddr == "" {
			pprofAddr = "127.0.0.1:6060"
		}
		go startPprof(ctx, pprofAddr)
	}

	fmt.Fprintf(os.Stderr, "chirps-bench listening on %s (GOMAXPROCS=%d debug=%v pool=%d/%d author_load=%s prepare_stmt=%v request_log=%s pprof=%s)\n",
		s.Address, runtime.GOMAXPROCS(0), s.Debug, s.MaxOpenConns, s.MaxIdleConns, authorLoad,
		strings.EqualFold(os.Getenv("BENCH_PREPARE_STMT"), "true") || os.Getenv("BENCH_PREPARE_STMT") == "1",
		firstNonEmpty(logMode, "off"), firstNonEmpty(os.Getenv("BENCH_PPROF"), "0"),
	)

	return app.Run(ctx)
}

func startPprof(ctx context.Context, addr string) {
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	srv := &http.Server{Addr: addr, Handler: mux}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()
	fmt.Fprintf(os.Stderr, "pprof listening on http://%s/debug/pprof/\n", addr)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintf(os.Stderr, "pprof error: %v\n", err)
	}
}

func seedDatabase(ctx context.Context, db *gorm.DB) error {
	ddl := []string{
		`CREATE TABLE IF NOT EXISTS authors (
			id BIGSERIAL PRIMARY KEY,
			name TEXT NOT NULL,
			username TEXT NOT NULL UNIQUE,
			created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
		)`,
		`CREATE TABLE IF NOT EXISTS chirps (
			id BIGSERIAL PRIMARY KEY,
			author_id BIGINT NOT NULL REFERENCES authors(id) ON DELETE CASCADE,
			body TEXT NOT NULL,
			created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
			updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
		)`,
		`CREATE INDEX IF NOT EXISTS idx_chirps_author_id ON chirps(author_id)`,
		`CREATE INDEX IF NOT EXISTS idx_chirps_created_at ON chirps(created_at DESC)`,
	}
	for _, stmt := range ddl {
		if err := db.WithContext(ctx).Exec(stmt).Error; err != nil {
			return fmt.Errorf("apply schema: %w", err)
		}
	}

	if err := db.WithContext(ctx).Exec(`TRUNCATE TABLE chirps, authors RESTART IDENTITY CASCADE`).Error; err != nil {
		return fmt.Errorf("truncate tables: %w", err)
	}

	baseTime := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	authors := []Author{
		{Name: "Amina Hassan", Username: "amina"},
		{Name: "Kenji Sato", Username: "kenji"},
		{Name: "Sofia Alvarez", Username: "sofia"},
		{Name: "Liam O'Connor", Username: "liam"},
		{Name: "Nadia Benali", Username: "nadia"},
		{Name: "Tomasz Nowak", Username: "tomasz"},
		{Name: "Priya Nair", Username: "priya"},
		{Name: "David Mensah", Username: "david"},
		{Name: "Elena Rossi", Username: "elena"},
		{Name: "Mateo Silva", Username: "mateo"},
	}
	for i := range authors {
		authors[i].CreatedAt = baseTime.Add(time.Duration(i) * time.Hour)
	}
	if err := db.WithContext(ctx).Create(&authors).Error; err != nil {
		return fmt.Errorf("insert authors: %w", err)
	}

	templates := []string{
		"Shipping small, well-tested PostgreSQL migrations keeps production deploys boring and predictable.",
		"Profiling before optimizing saves hours: measure CPU, allocations, and SQL round trips first.",
		"Explicit projections keep database models decoupled from public JSON contracts.",
		"Connection pool sizing matters more than people expect once request concurrency ramps up.",
		"Read-only benchmarks are great for surfacing middleware, routing, and serialization overhead.",
		"Typed handlers and strict query parameter validation catch mistakes at the edge.",
		"Just tested cursor pagination vs offset pagination—removing COUNT(*) cuts query work in half.",
		"Keep-alive connection reuse makes a dramatic difference for high-throughput API clients.",
		"Watching p99 latency under saturation tells you where queuing begins long before errors appear.",
		"Clean defaults out of the box, with clear knobs for pool limits and memory headroom.",
	}

	chirps := make([]Chirp, 200)
	for i := 0; i < 200; i++ {
		author := authors[i%len(authors)]
		ts := baseTime.Add(time.Duration(i+1) * 5 * time.Minute)
		chirps[i] = Chirp{
			AuthorID:  author.ID,
			Body:      fmt.Sprintf("Chirp #%03d: %s", i+1, templates[i%len(templates)]),
			CreatedAt: ts,
			UpdatedAt: ts,
		}
	}
	if err := db.WithContext(ctx).CreateInBatches(&chirps, 50).Error; err != nil {
		return fmt.Errorf("insert chirps: %w", err)
	}
	if err := db.WithContext(ctx).Exec(`ANALYZE authors; ANALYZE chirps;`).Error; err != nil {
		return fmt.Errorf("analyze tables: %w", err)
	}
	return nil
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

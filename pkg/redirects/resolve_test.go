package redirects

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"gorm.io/gorm"
)

// The redirects manifest requires PostgreSQL. Snapshot tests exercise LEFT
// and generate_series against the real recorded migration.
func redirectDB(t testing.TB) *gorm.DB {
	t.Helper()
	db := postgres.New(t).DB
	apptest.Migrate(t, db, Descriptor())
	return db
}

func TestRejectSQLite(t *testing.T) {
	cfg := settings.Defaults()
	cfg.DatabaseURL = ":memory:"
	db, err := database.Open(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := database.Close(db); err != nil {
			t.Error(err)
		}
	})
	apptest.Migrate(t, db, Descriptor())
	if _, err := New(db, Options{}); err == nil || !strings.Contains(err.Error(), "PostgreSQL is required") {
		t.Fatalf("expected PostgreSQL requirement, got %v", err)
	}
}

func TestCachedRuleValidation(t *testing.T) {
	client := testClient(t, 8)
	s := &Service{cache: client}
	ctx := t.Context()
	valid := Redirect{OldPath: "/old", NewPath: "/new", StatusCode: 301, Active: true}
	for _, edit := range []func(*Redirect){
		func(r *Redirect) { r.NewPath = "//evil.test" },
		func(r *Redirect) { r.NewPath = "https://partner.example/x" },
		func(r *Redirect) { r.NewPath = "/%6fld?x=1#top" },
		func(r *Redirect) { r.StatusCode = 200 },
		func(r *Redirect) { r.Active = false },
		func(r *Redirect) { r.OldPath = "/another" },
		nil,
	} {
		row := valid
		if edit != nil {
			edit(&row)
		}
		raw, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		if err := client.Set(ctx, cacheKey("/old"), raw, time.Minute); err != nil {
			t.Fatal(err)
		}
		got := s.cached(ctx, "/old")
		if (got != nil) != (edit == nil) {
			t.Fatalf("cached %+v returned %+v", row, got)
		}
	}
}

func TestScannerIsolationAndRefresh(t *testing.T) {
	db := redirectDB(t)
	for _, shared := range []bool{false, true} {
		t.Run(fmt.Sprintf("shared=%v", shared), func(t *testing.T) {
			captured, q := postgres.Capture(db)
			opts := Options{CacheTTL: time.Minute}
			var keys []string
			if shared {
				opts.Cache = testClient(t, 128)
				keys = seedApplication(t, opts.Cache, 128)
			}
			s := testService(t, captured, opts)
			var wg sync.WaitGroup
			for i := range 16 {
				wg.Go(func() {
					for j := range 128 {
						if _, ok, err := s.Resolve(t.Context(), fmt.Sprintf("/scan/%d/%d", i, j)); ok || err != nil {
							t.Errorf("scanner: found=%v, error=%v", ok, err)
							return
						}
					}
				})
			}
			wg.Wait()
			q.AssertCount(t, 1)
			if shared && len(survivingKeys(t, opts.Cache, keys)) != 128 {
				t.Fatal("scanner evicted app keys")
			}

			ctx := t.Context()
			row, err := s.Create(ctx, Redirect{OldPath: "/old", NewPath: "/new", Active: true, StatusCode: 301})
			if err != nil {
				t.Fatal(err)
			}
			got, ok, err := s.Resolve(ctx, "/old")
			if err != nil || !ok || got.NewPath != "/new" {
				t.Fatal(got, ok, err)
			}
			got.NewPath = "//evil.test"
			if got, ok, err := s.Resolve(ctx, "/old"); err != nil || !ok || got.NewPath != "/new" {
				t.Fatal(got, ok, err)
			}

			abort := errors.New("rollback")
			err = database.Atomic(ctx, db, func(tx *gorm.DB) error {
				bound := s.WithDB(tx)
				if err := bound.Delete(ctx, row.ID); err != nil {
					return err
				}
				if _, ok, err := bound.Resolve(ctx, "/old"); ok || err != nil {
					t.Fatal(ok, err)
				}
				return abort
			})
			if !errors.Is(err, abort) {
				t.Fatal(err)
			}
			if _, ok, err := s.Resolve(ctx, "/old"); err != nil || !ok {
				t.Fatal(ok, err)
			}
			q.Reset()
			row.OldPath = "/renamed"
			if _, err := s.Update(ctx, *row); err != nil {
				t.Fatal(err)
			}
			q.Reset()
			if _, ok, err := s.Resolve(ctx, "/old"); ok || err != nil {
				t.Fatal(ok, err)
			}
			if _, ok, err := s.Resolve(ctx, "/renamed"); !ok || err != nil {
				t.Fatal(ok, err)
			}
			q.AssertCount(t, 1)
			if err := s.Delete(ctx, row.ID); err != nil {
				t.Fatal(err)
			}
			if _, ok, err := s.Resolve(ctx, "/renamed"); ok || err != nil {
				t.Fatal(ok, err)
			}
		})
	}
}

func TestRemoteWriteFreshness(t *testing.T) {
	db := redirectDB(t)
	client := testClient(t, 16)
	writer := testService(t, db, Options{Cache: client})
	reader := testService(t, db, Options{Cache: client, CacheTTL: 20 * time.Millisecond})
	uncached := testService(t, db, Options{})
	ctx := t.Context()
	for _, s := range []*Service{reader, uncached} {
		if _, ok, err := s.Resolve(ctx, "/old"); ok || err != nil {
			t.Fatal(ok, err)
		}
	}
	if _, err := writer.Create(ctx, Redirect{OldPath: "/old", NewPath: "/new", StatusCode: 301, Active: true}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := uncached.Resolve(ctx, "/old"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	time.Sleep(reader.cacheTTL)
	if _, ok, err := reader.Resolve(ctx, "/old"); !ok || err != nil {
		t.Fatal(ok, err)
	}
}

func TestOverflowAndUnsafeRules(t *testing.T) {
	db := redirectDB(t)
	ctx := t.Context()
	if err := db.Exec("INSERT INTO redirects_redirects (old_path,new_path) VALUES ('/bad','//evil.test')").Error; err != nil {
		t.Fatal(err)
	}
	client := testClient(t, 64)
	captured, q := postgres.Capture(db)
	s := testService(t, captured, Options{Cache: client})
	handler := s.Middleware(http.NotFoundHandler())
	check404 := func(path string) {
		t.Helper()
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != 404 || rec.Header().Get("Location") != "" {
			t.Fatal(rec.Code, rec.Header())
		}
	}
	check404("/bad")
	check404("/bad")
	q.AssertCount(t, 1)
	if err := db.Exec("INSERT INTO redirects_redirects (old_path,new_path) SELECT '/r/' || n, '/safe' FROM generate_series(1, ?) n", maxSnapshotRows).Error; err != nil {
		t.Fatal(err)
	}
	s = testService(t, captured, Options{Cache: client})
	handler = s.Middleware(http.NotFoundHandler())
	keys := seedApplication(t, client, 64)
	q.Reset()
	check404("/missing")
	check404("/missing")
	q.AssertCount(t, 2) // one bounded probe, one point query
	for i := range 128 {
		check404(fmt.Sprintf("/probe/%d", i))
	}
	if len(survivingKeys(t, client, keys)) != 64 {
		t.Fatal("overflow polluted shared cache")
	}
	poison := Redirect{OldPath: "/bad", NewPath: "https://evil.test/", Active: true, StatusCode: 301}
	raw, err := json.Marshal(poison)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Set(ctx, cacheKey("/bad"), raw, time.Minute); err != nil {
		t.Fatal(err)
	}
	check404("/bad")
	q.Reset()
	for range 2 {
		if r, ok, err := s.Resolve(ctx, "/r/1"); err != nil || !ok || r.NewPath != "/safe" {
			t.Fatal(r, ok, err)
		}
	}
	q.AssertCount(t, 1)
	long := "/" + strings.Repeat("x", 1100)
	r, err := s.Create(ctx, Redirect{OldPath: long, NewPath: "/long", Active: true, StatusCode: 302})
	if err != nil {
		t.Fatal(err)
	}
	if got, ok, err := s.Resolve(ctx, long); err != nil || !ok || got.ID != r.ID {
		t.Fatal(got, ok, err)
	}
	if err := s.Delete(ctx, r.ID); err != nil {
		t.Fatal(err)
	}
	check404(long)
}

func TestOversizedTargetNeverTruncated(t *testing.T) {
	s := testService(t, redirectDB(t), Options{CacheTTL: time.Nanosecond})
	target := "/" + strings.Repeat("x", maxPathBytes+100)
	if _, err := s.Create(t.Context(), Redirect{OldPath: "/old", NewPath: target, Active: true, StatusCode: 302}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if got, ok, err := s.Resolve(ctx, "/old"); err != nil || !ok || got.NewPath != target {
		t.Fatal(got, ok, err)
	}
}

// Done signals when this caller has joined the flight and started waiting.
type waitingContext struct {
	context.Context
	joined chan struct{}
	once   sync.Once
}

func (c *waitingContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.joined) })
	return c.Context.Done()
}

func TestCoalescedCancellation(t *testing.T) {
	db := redirectDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := db.Create(&Redirect{OldPath: "/old", NewPath: "/new", Active: true, StatusCode: 301}).Error; err != nil {
		t.Fatal(err)
	}
	var queries atomic.Int32
	release := make(chan struct{})
	started := make(chan context.Context, 32)
	if err := db.Callback().Query().Before("gorm:query").Register("test:pause", func(tx *gorm.DB) {
		queries.Add(1)
		work := tx.Statement.Context
		started <- work
		select {
		case <-release:
		case <-work.Done():
		case <-ctx.Done():
		}
	}); err != nil {
		t.Fatal(err)
	}
	s := testService(t, db, Options{})
	start := func(parent context.Context, path string) <-chan error {
		t.Helper()
		waiter := &waitingContext{Context: parent, joined: make(chan struct{})}
		done := make(chan error, 1)
		go func() {
			r, ok, err := s.Resolve(waiter, path)
			if err == nil && (ok != (path == "/old") || ok && r.NewPath != "/new") {
				err = fmt.Errorf("unexpected result %v %v", r, ok)
			}
			done <- err
		}()
		select {
		case <-waiter.joined:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		return done
	}
	workStarted := func() context.Context {
		t.Helper()
		select {
		case work := <-started:
			return work
		case <-ctx.Done():
			t.Fatal(ctx.Err())
			return nil
		}
	}

	alone, stop := context.WithCancel(ctx)
	first := start(alone, "/missing")
	work := workStarted()
	stop()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	select {
	case <-work.Done():
	case <-ctx.Done():
		t.Fatal("query survived its last waiter")
	}

	var results []<-chan error
	for _, path := range []string{"/missing", "/old"} {
		leader, leave := context.WithCancel(ctx)
		first := start(leader, path)
		work := workStarted()
		follower, quit := context.WithCancel(ctx)
		second := start(follower, path)
		for range 8 {
			results = append(results, start(ctx, path))
		}
		leave()
		quit()
		for _, done := range []<-chan error{first, second} {
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
		}
		if work.Err() != nil {
			t.Fatal("canceled another caller's query")
		}
	}
	close(release)
	for _, done := range results {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if n := queries.Load(); n != 3 {
		t.Fatalf("queries=%d, want one abandoned and two shared", n)
	}
}

func TestCommitDetachesStaleRefresh(t *testing.T) {
	db := redirectDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	read, release := make(chan struct{}), make(chan struct{})
	var paused atomic.Bool
	if err := db.Callback().Query().After("gorm:query").Register("test:after-read", func(tx *gorm.DB) {
		if paused.CompareAndSwap(false, true) {
			close(read)
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	s := testService(t, db, Options{CacheTTL: time.Minute})
	done := make(chan error, 1)
	go func() { _, _, err := s.Resolve(ctx, "/old"); done <- err }()
	select {
	case <-read:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err := s.Create(ctx, Redirect{OldPath: "/old", NewPath: "/new", Active: true, StatusCode: 301}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.Resolve(ctx, "/old"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.Resolve(ctx, "/old"); !ok || err != nil {
		t.Fatal(ok, err)
	}
}

func TestCVERedirectRules(t *testing.T) {
	t.Run("CVE-2021-32052", func(t *testing.T) {
		s := Service{allowedHosts: map[string]struct{}{"partner.example": {}}}
		for _, target := range []string{"/\u2003x", "https://partner.example/\u009f", "https://partner.example/a\u00a0b"} {
			if s.Validate(Redirect{OldPath: "/old", NewPath: target, StatusCode: 301}) == nil {
				t.Errorf("accepted target %q", target)
			}
		}
		if err := s.Validate(Redirect{OldPath: "/old", NewPath: "https://partner.example/a%20b", StatusCode: 301}); err != nil {
			t.Fatal(err)
		}
	})
}

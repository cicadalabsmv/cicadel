package redirects

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/cache"
	"gorm.io/gorm"
)

func testClient(t testing.TB, size int) *cache.Client {
	t.Helper()
	backend, err := cache.NewMemoryBackend(size, 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	reg, err := cache.NewRegistry(map[string]cache.Alias{
		"default": {Backend: backend, Namespace: "redirect-test", Version: "v1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	client, err := reg.Lookup("default")
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func testService(t testing.TB, db *gorm.DB, opts Options) *Service {
	t.Helper()
	s, err := New(db, opts)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func seedApplication(t testing.TB, client *cache.Client, size int) []string {
	t.Helper()
	keys := make([]string, size)
	for i := range keys {
		keys[i] = "app:" + strconv.Itoa(i)
		if err := client.Set(t.Context(), keys[i], []byte("value"), time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	// Shards can fill unevenly. Only count entries still present at baseline.
	return survivingKeys(t, client, keys)
}

func survivingKeys(t testing.TB, client *cache.Client, keys []string) []string {
	t.Helper()
	var live []string
	for _, k := range keys {
		if _, ok, err := client.Get(t.Context(), k); err != nil {
			t.Fatal(err)
		} else if ok {
			live = append(live, k)
		}
	}
	return live
}

func benchmarkDB(b *testing.B) *gorm.DB {
	db := redirectDB(b)
	if err := db.Create(&Redirect{OldPath: "/old", NewPath: "/new", StatusCode: 301, Active: true}).Error; err != nil {
		b.Fatal(err)
	}
	return db
}

func BenchmarkScanner(b *testing.B) {
	db := benchmarkDB(b)
	for _, name := range []string{"Uncached", "LocalTTL", "Shared"} {
		b.Run(name, func(b *testing.B) {
			var opts Options
			var keys []string
			switch name {
			case "LocalTTL":
				opts.CacheTTL = time.Minute
			case "Shared":
				opts.Cache = testClient(b, 10000)
				keys = seedApplication(b, opts.Cache, 10000)
			}
			captured, queries := postgres.Capture(db)
			handler := testService(b, captured, opts).Middleware(http.NotFoundHandler())
			req := httptest.NewRequest("GET", "/", nil)
			i := 0
			for b.Loop() {
				req.URL.Path = "/scan/" + strconv.Itoa(i)
				i++
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, req)
				if w.Code != 404 {
					b.Fatalf("scanner status %d", w.Code)
				}
			}
			b.ReportMetric(float64(len(queries.Snapshot())), "queries")
			if keys != nil {
				lost := len(keys) - len(survivingKeys(b, opts.Cache, keys))
				b.ReportMetric(100*float64(lost)/float64(len(keys)), "app-evicted-%")
			}
		})
	}
}

func BenchmarkStampede(b *testing.B) {
	db := benchmarkDB(b)
	for _, path := range []string{"/missing", "/old"} {
		b.Run(path[1:], func(b *testing.B) {
			captured, queries := postgres.Capture(db)
			s := testService(b, captured, Options{})
			for b.Loop() {
				start := make(chan struct{})
				var wg sync.WaitGroup
				for range 32 {
					wg.Go(func() {
						<-start
						if _, found, err := s.Resolve(b.Context(), path); err != nil || found != (path == "/old") {
							b.Errorf("found %v, err %v", found, err)
						}
					})
				}
				close(start)
				wg.Wait()
			}
			b.ReportMetric(float64(len(queries.Snapshot()))/float64(b.N), "queries/burst")
		})
	}
}

func BenchmarkCachedMiddleware(b *testing.B) {
	s := testService(b, benchmarkDB(b), Options{Cache: testClient(b, 10000)})
	handler := s.Middleware(http.NotFoundHandler())
	req := httptest.NewRequest("GET", "/old", nil)
	if _, found, err := s.Resolve(b.Context(), "/old"); err != nil || !found {
		b.Fatal(found, err)
	}
	for b.Loop() {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != 301 {
			b.Fatal(w.Code)
		}
	}
}

// Command benchmarks measures local HTTP overhead and a database/template workload.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"github.com/cicadalabsmv/cicadel/pkg/templates"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"gorm.io/gorm"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"sort"
	"sync"
	"sync/atomic"
	"testing/fstest"
	"time"
)

type record struct {
	ID    int64
	Title string
}

func (record) TableName() string { return "cicadel_benchmark_records" }

type result struct {
	Name                                              string
	Requests, Concurrency, Errors                     int
	RequestsPerSecond                                 float64
	P50Microseconds, P95Microseconds, P99Microseconds int64
}

func measure(name string, h http.Handler, n, concurrency int) result {
	server := httptest.NewServer(h)
	defer server.Close()
	transport := &http.Transport{MaxIdleConns: concurrency, MaxIdleConnsPerHost: concurrency}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
	latency := make([]time.Duration, n)
	var next atomic.Int64
	var failures atomic.Int64
	var wg sync.WaitGroup
	start := time.Now()
	for range concurrency {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				i := int(next.Add(1) - 1)
				if i >= n {
					return
				}
				begin := time.Now()
				res, e := client.Get(server.URL + "/")
				if e != nil {
					failures.Add(1)
				} else {
					_, e = io.Copy(io.Discard, res.Body)
					res.Body.Close()
					if res.StatusCode != 200 || e != nil {
						failures.Add(1)
					}
				}
				latency[i] = time.Since(begin)
			}
		}()
	}
	wg.Wait()
	elapsed := time.Since(start)
	sort.Slice(latency, func(i, j int) bool { return latency[i] < latency[j] })
	return result{name, n, concurrency, int(failures.Load()), float64(n) / elapsed.Seconds(), latency[(n-1)*50/100].Microseconds(), latency[(n-1)*95/100].Microseconds(), latency[(n-1)*99/100].Microseconds()}
}
func main() {
	n := flag.Int("n", 2000, "requests per workload")
	c := flag.Int("c", 16, "concurrent clients")
	flag.Parse()
	if *n < 1 || *c < 1 {
		panic("positive counts required")
	}
	s := settings.Defaults()
	s.Debug = true
	handler := func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) }
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", handler)
	route := urls.Path("GET", "/", "home", handler)
	router, _ := urls.New(route)
	app, _ := cicadel.New(s, []cicadel.App{{Name: "bench", Routes: []urls.Route{route}}})
	results := []result{measure("standard HTTP mux", mux, *n, *c), measure("named router", router, *n, *c), measure("application limits and headers", app, *n, *c)}
	var postgresVersion string
	if dsn := os.Getenv("CICADEL_TEST_DATABASE_URL"); dsn != "" {
		s.DatabaseURL = dsn
		db, e := database.Open(context.Background(), s)
		if e != nil {
			panic(e)
		}
		pool, _ := db.DB()
		defer pool.Close()
		pool.QueryRow("SELECT version()").Scan(&postgresVersion)
		pool.Exec("DROP TABLE IF EXISTS cicadel_benchmark_records")
		defer pool.Exec("DROP TABLE IF EXISTS cicadel_benchmark_records")
		if e = db.Exec("CREATE TABLE cicadel_benchmark_records (id BIGSERIAL PRIMARY KEY,title TEXT NOT NULL)").Error; e != nil {
			panic(e)
		}
		for i := range 100 {
			if e = db.Create(&record{Title: fmt.Sprintf("Article %d", i)}).Error; e != nil {
				panic(e)
			}
		}
		engine, _ := templates.New(nil, fstest.MapFS{"list.html": {Data: []byte(`<ul>{{range .}}<li>{{.Title}}</li>{{end}}</ul>`)}})
		dbHandler := func(w http.ResponseWriter, r *http.Request) {
			var rows []record
			if e := db.WithContext(r.Context()).Order("id").Limit(20).Find(&rows).Error; e != nil {
				w.WriteHeader(500)
				return
			}
			if e := engine.HTML(w, 200, "list.html", rows); e != nil {
				w.WriteHeader(500)
			}
		}
		full, _ := cicadel.New(s, []cicadel.App{{Name: "db", Routes: []urls.Route{urls.Path("GET", "/", "home", dbHandler)}}})
		results = append(results, measure("GORM read 20 rows and render HTML", full, *n, *c))
		write := func(w http.ResponseWriter, r *http.Request) {
			if e := db.WithContext(r.Context()).Transaction(func(tx *gorm.DB) error { return tx.Create(&record{Title: "benchmark write"}).Error }); e != nil {
				w.WriteHeader(500)
				return
			}
			w.Write([]byte("ok"))
		}
		writer, _ := cicadel.New(s, []cicadel.App{{Name: "write", Routes: []urls.Route{urls.Path("GET", "/", "home", write)}}})
		results = append(results, measure("GORM transactional insert (benchmark only)", writer, *n, *c))
	}
	report := struct {
		Go, OS, Arch string
		CPUs         int
		PostgreSQL   string
		Results      []result
	}{runtime.Version(), runtime.GOOS, runtime.GOARCH, runtime.NumCPU(), postgresVersion, results}
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	if e := encoder.Encode(report); e != nil {
		panic(e)
	}
	for _, r := range results {
		if r.Errors > 0 {
			os.Exit(1)
		}
	}
}

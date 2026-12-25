package api_test

import (
	"fmt"
	"net/http"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/api"
	"github.com/cicadalabsmv/cicadel/pkg/cache"
	"github.com/cicadalabsmv/cicadel/pkg/middleware/ratelimit"
)

func clientThrottle(t testing.TB, limit int, now func() time.Time) http.Handler {
	t.Helper()
	mem, err := cache.NewMemoryBackend(10000, 128)
	if err != nil {
		t.Fatal(err)
	}
	reg, err := cache.NewRegistry(map[string]cache.Alias{"limits": {Backend: mem, Namespace: "test", Version: "1"}})
	if err != nil {
		t.Fatal(err)
	}
	client, err := reg.Lookup("limits")
	if err != nil {
		t.Fatal(err)
	}
	th, err := api.NewThrottle(ratelimit.Config{
		Cache: client, Name: "api", Limit: limit, Window: time.Minute, Now: now,
	}, api.ThrottleClient, nil)
	if err != nil {
		t.Fatal(err)
	}
	return th.Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
}

type throttleWriter struct {
	header http.Header
	code   int
}

func (w *throttleWriter) Header() http.Header         { return w.header }
func (w *throttleWriter) WriteHeader(code int)        { w.code = code }
func (w *throttleWriter) Write(p []byte) (int, error) { return len(p), nil }

func BenchmarkThrottleParallel(b *testing.B) {
	for _, clients := range []int{100, 1000, 10000} {
		for _, mode := range []string{"steady", "rollover"} {
			b.Run(fmt.Sprintf("%s/%d", mode, clients), func(b *testing.B) {
				addresses := make([]string, clients)
				for i := range addresses {
					addresses[i] = fmt.Sprintf("10.0.%d.%d:1234", i/256, i%256)
				}
				start := time.Unix(1_800_000_000, 0)
				var seq atomic.Uint64
				now := func() time.Time { return start }
				if mode == "rollover" {
					// Advance one window per pass over the client population.
					now = func() time.Time { return start.Add(time.Duration((seq.Load()-1)/uint64(clients)) * time.Minute) }
				}
				h := clientThrottle(b, 1_000_000_000, now)
				workers := runtime.GOMAXPROCS(0)
				var worker atomic.Int32
				var mu sync.Mutex
				var samples []time.Duration
				b.ReportAllocs()
				b.ResetTimer()
				b.RunParallel(func(pb *testing.PB) {
					w := &throttleWriter{header: make(http.Header)}
					r := new(http.Request)
					offset := int(worker.Add(1)-1) * clients / workers
					local := make([]time.Duration, 0, b.N/workers/257+1)
					for i := 0; pb.Next(); i++ {
						idx := (offset + i) % clients
						if mode == "rollover" {
							idx = int((seq.Add(1) - 1) % uint64(clients))
						}
						r.RemoteAddr = addresses[idx]
						if i%257 == 0 {
							begin := time.Now()
							h.ServeHTTP(w, r)
							local = append(local, time.Since(begin))
						} else {
							h.ServeHTTP(w, r)
						}
						if w.code != http.StatusNoContent {
							b.Errorf("status %d", w.code)
							return
						}
					}
					mu.Lock()
					samples = append(samples, local...)
					mu.Unlock()
				})
				b.StopTimer()
				slices.Sort(samples)
				if len(samples) > 0 {
					b.ReportMetric(float64(samples[len(samples)*99/100]), "p99-ns")
				}
			})
		}
	}
}

func TestThrottleConcurrentClientsAndRollover(t *testing.T) {
	const clients, workers, limit = 100, 8, 3
	now := time.Unix(1_800_000_000, 0)
	h := clientThrottle(t, limit, func() time.Time { return now })
	for window := range 2 {
		var allowed [clients]atomic.Int32
		var wg sync.WaitGroup
		for worker := range workers {
			wg.Go(func() {
				for i := range clients {
					client := (i + worker) % clients
					r := &http.Request{RemoteAddr: fmt.Sprintf("192.0.2.%d:1234", client)}
					w := &throttleWriter{header: make(http.Header)}
					h.ServeHTTP(w, r)
					switch w.code {
					case http.StatusNoContent:
						allowed[client].Add(1)
					case http.StatusTooManyRequests:
						if w.header.Get("Retry-After") != "60" || w.header.Get("RateLimit-Remaining") != "0" {
							t.Errorf("rejection headers %v", w.header)
						}
					default:
						t.Errorf("unexpected status %d", w.code)
					}
					w.header.Add("RateLimit-Policy", "extra")
					if w.header.Get("RateLimit-Limit") != "3" || w.header.Get("RateLimit-Reset") != "60" {
						t.Errorf("headers %v", w.header)
					}
				}
			})
		}
		wg.Wait()
		for i := range clients {
			if got := allowed[i].Load(); got != limit {
				t.Fatalf("window %d, client %d: allowed %d, want %d", window, i, got, limit)
			}
		}
		now = now.Add(time.Minute)
	}
}

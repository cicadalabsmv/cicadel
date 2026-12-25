package compress

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func BenchmarkGzip(b *testing.B) {
	for _, format := range []string{"JSON", "HTML"} {
		for _, kib := range []int{2, 4, 8, 32} {
			contentType, body := benchmarkBody(format, kib<<10)
			for _, workers := range []int{1, 100, 500} {
				name := fmt.Sprintf("%s/%dKiB/workers=%d", format, kib, workers)
				b.Run(name, func(b *testing.B) {
					benchmarkGzip(b, contentType, body, workers)
				})
			}
		}
	}
}

// Generate complete documents of an exact size with varying records.
func benchmarkBody(format string, size int) (string, []byte) {
	ct, prefix, suffix := "application/json", "[", "]"
	row := `{"id":%d,"author":"user%d","title":"Post %d","likes":%d}`
	if format == "HTML" {
		ct, prefix, suffix = "text/html", "<!doctype html><ul>", "</ul>"
		row = `<li id="p%d"><b>user%d</b> Post %d (%d likes)</li>`
	}
	var body strings.Builder
	body.WriteString(prefix)
	for i := 1; ; i++ {
		record := fmt.Sprintf(row, i, i%17, i, i*37%113)
		if format == "JSON" && i > 1 {
			record = "," + record
		}
		if body.Len()+len(record)+len(suffix) > size {
			break
		}
		body.WriteString(record)
	}
	body.WriteString(strings.Repeat(" ", size-body.Len()-len(suffix)))
	body.WriteString(suffix)
	return ct, []byte(body.String())
}

type benchmarkResponse struct {
	header http.Header
	slow   bool
	size   int
}

func (w *benchmarkResponse) Header() http.Header { return w.header }
func (w *benchmarkResponse) WriteHeader(int)     {}
func (w *benchmarkResponse) Write(p []byte) (int, error) {
	// Simulate one blocked send per response after the 10-byte gzip header.
	if w.slow && w.size <= 10 && w.size+len(p) > 10 {
		time.Sleep(time.Millisecond)
	}
	w.size += len(p)
	return len(p), nil
}

func benchmarkGzip(b *testing.B, ct string, body []byte, workers int) {
	mw, err := Gzip(Config{})
	if err != nil {
		b.Fatal(err)
	}
	h := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", ct)
		_, _ = w.Write(body)
	}))
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Accept-Encoding", "br, GZip;q=0.8")
	sinks := make([]benchmarkResponse, workers)
	for i := range sinks {
		sinks[i] = benchmarkResponse{header: make(http.Header), slow: workers > 1}
	}

	// Clear previous middleware instances (including sync.Pool victims).
	runtime.GC()
	runtime.GC()
	stop, peak := make(chan struct{}), make(chan uint64)
	go sampleHeap(stop, peak)
	var wg sync.WaitGroup
	b.ReportAllocs()
	b.ResetTimer()
	for i := range min(workers, b.N) {
		wg.Go(func() {
			w := &sinks[i]
			for j := i; j < b.N; j += workers {
				clear(w.header)
				w.size = 0
				h.ServeHTTP(w, req)
			}
		})
	}
	wg.Wait()
	b.StopTimer()
	close(stop)
	b.ReportMetric(float64(<-peak)/(1<<20), "peak-HeapInuse-MiB")
	if sinks[0].header.Get("Content-Encoding") != "gzip" {
		b.Fatal("response was not compressed")
	}
	b.ReportMetric(100*float64(sinks[0].size)/float64(len(body)), "wire-%")
}

func sampleHeap(stop <-chan struct{}, result chan<- uint64) {
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	var stats runtime.MemStats
	var peak uint64
	for {
		select {
		case <-ticker.C:
			runtime.ReadMemStats(&stats)
			peak = max(peak, stats.HeapInuse)
		case <-stop:
			runtime.ReadMemStats(&stats)
			result <- max(peak, stats.HeapInuse)
			return
		}
	}
}

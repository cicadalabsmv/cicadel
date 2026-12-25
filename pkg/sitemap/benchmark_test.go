package sitemap_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/sitemap"
)

// Discard the response body so the benchmark doesn't measure a second copy
// of the entire XML document in a ResponseRecorder.
func benchmarkRequest(b *testing.B, site *sitemap.Site) {
	rec := httptest.NewRecorder()
	rec.Body = nil
	site.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil))
	if rec.Code != http.StatusOK {
		b.Errorf("GET /sitemap.xml returned %d", rec.Code)
	}
}

func benchmarkSite(b *testing.B, size int) *sitemap.Site {
	items := make([]sitemap.Item, size)
	for i := range items {
		items[i] = sitemap.Item{
			Path:       fmt.Sprintf("/articles/%d", i),
			LastMod:    time.Unix(1700000000+int64(i), 0),
			ChangeFreq: sitemap.Weekly,
			Priority:   0.75,
		}
	}
	site, err := sitemap.New(sitemap.Config{
		BaseURL: "https://example.com",
		Sections: []sitemap.Section{{
			Name:  "articles",
			Items: func(context.Context) ([]sitemap.Item, error) { return items, nil },
		}},
	})
	if err != nil {
		b.Fatal(err)
	}
	return site
}

func BenchmarkSitemapURLSet10k(b *testing.B) {
	site := benchmarkSite(b, 10000)
	for b.Loop() {
		benchmarkRequest(b, site)
	}
}

func BenchmarkSitemapURLSet50k(b *testing.B) {
	site := benchmarkSite(b, 50000)
	for b.Loop() {
		benchmarkRequest(b, site)
	}
}

func BenchmarkSitemapIndex(b *testing.B) {
	for _, delay := range []time.Duration{0, time.Millisecond} {
		b.Run("count="+delay.String(), func(b *testing.B) {
			sections := make([]sitemap.Section, 8)
			for i := range sections {
				sections[i] = sitemap.Section{
					Name: fmt.Sprintf("articles%d", i),
					Count: func(context.Context) (int, error) {
						time.Sleep(delay)
						return 500000, nil
					},
					Page: func(context.Context, int, int) ([]sitemap.Item, error) {
						panic("unexpected page fetch")
					},
				}
			}
			site, err := sitemap.New(sitemap.Config{BaseURL: "https://example.com", Sections: sections})
			if err != nil {
				b.Fatal(err)
			}
			for b.Loop() {
				benchmarkRequest(b, site)
			}
		})
	}
}

// Each operation is a batch of ten requests sharing one immutable input.
// Peak heap is sampled process-wide, including the input and uncollected garbage.
func BenchmarkSitemapURLSet50kConcurrent(b *testing.B) {
	const batch = 10
	site := benchmarkSite(b, 50000)
	runtime.GC()
	done := make(chan struct{})
	peak := make(chan uint64)
	go func() {
		ticker := time.NewTicker(2 * time.Millisecond)
		defer ticker.Stop()
		var stats runtime.MemStats
		var high uint64
		for {
			select {
			case <-ticker.C:
				runtime.ReadMemStats(&stats)
				high = max(high, stats.HeapAlloc)
			case <-done:
				peak <- high
				return
			}
		}
	}()
	for b.Loop() {
		var wg sync.WaitGroup
		for range batch {
			wg.Go(func() { benchmarkRequest(b, site) })
		}
		wg.Wait()
	}
	close(done)
	b.ReportMetric(float64(<-peak)/(1<<20), "MiB-peak-heap")
	b.ReportMetric(float64(batch*b.N)/b.Elapsed().Seconds(), "requests/s")
}

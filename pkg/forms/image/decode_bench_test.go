package image_test

import (
	"bytes"
	"fmt"
	stdimage "image"
	"image/png"
	"runtime"
	"sync"
	"testing"
	"time"

	img "github.com/cicadalabsmv/cicadel/pkg/forms/image"
)

// One operation is a burst of simultaneous 25 MP validations. Sample the
// high-water mark separately from total allocated bytes reported by benchmem.
func BenchmarkValidateBurst(b *testing.B) {
	for _, depth := range []int{8, 16} {
		for _, n := range []int{8, 16} {
			b.Run(fmt.Sprintf("PNG%d/%d", depth, n), func(b *testing.B) {
				var buf bytes.Buffer
				rect := stdimage.Rect(0, 0, 5000, 5000)
				var src stdimage.Image
				if depth == 8 {
					src = stdimage.NewNRGBA(rect)
				} else {
					src = stdimage.NewNRGBA64(rect)
				}
				if err := png.Encode(&buf, src); err != nil {
					b.Fatal(err)
				}
				data := buf.Bytes()
				runtime.GC()
				var stats runtime.MemStats
				runtime.ReadMemStats(&stats)
				base, peak := stats.HeapInuse, stats.HeapInuse
				b.ReportAllocs()
				for b.Loop() {
					var wg sync.WaitGroup
					done := make(chan struct{})
					for range n {
						wg.Go(func() {
							if _, err := img.Validate(bytes.NewReader(data), img.Policy{}); err != nil {
								b.Error(err)
							}
						})
					}
					go func() { wg.Wait(); close(done) }()
					ticker := time.NewTicker(5 * time.Millisecond)
				sample:
					for {
						select {
						case <-done:
							break sample
						case <-ticker.C:
							runtime.ReadMemStats(&stats)
							peak = max(peak, stats.HeapInuse)
						}
					}
					ticker.Stop()
				}
				b.ReportMetric(float64(peak-base)/(1<<20), "peak-MiB")
			})
		}
	}
}

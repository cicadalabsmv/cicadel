package observability

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"
)

func BenchmarkRotatingFile(b *testing.B) {
	b.Run("sync", func(b *testing.B) {
		benchmarkFileModes(b, OpenRotatingFile)
	})
	b.Run("buffered", func(b *testing.B) {
		benchmarkFileModes(b, func(path string, max int64, backups int) (*RotatingFile, error) {
			return OpenBufferedRotatingFile(path, max, backups, 8<<10)
		})
	})
}

type openBenchmarkLog func(string, int64, int) (*RotatingFile, error)

func benchmarkFileModes(b *testing.B, open openBenchmarkLog) {
	for _, tc := range []struct {
		name string
		max  int64
	}{
		{"append", 1 << 60},
		{"rotate", 1 << 20},
	} {
		for _, workers := range []int{1, 8, 32, 128} {
			b.Run(fmt.Sprintf("%s/g%d", tc.name, workers), func(b *testing.B) {
				benchmarkFileWrites(b, workers, tc.max, open)
			})
		}
	}
}

func benchmarkFileWrites(b *testing.B, workers int, maxBytes int64, open openBenchmarkLog) {
	path := filepath.Join(b.TempDir(), "http.log")
	record := []byte(`{"time":"2026-01-01T00:00:00Z","level":"INFO","msg":"request","request_id":"0123456789abcdef0123456789abcdef","method":"GET","status":200,"bytes":512,"duration":1234567}`)
	for len(record) < 199 {
		record = append(record, ' ')
	}
	record = append(record, '\n')
	latency := make([]time.Duration, b.N)
	b.SetBytes(int64(len(record)))
	b.ResetTimer()
	b.StopTimer()
	// Bound temporary disk usage even for a fast buffered writer. Include
	// the final drain in throughput, but time only Write for percentiles.
	for offset := 0; offset < b.N; {
		count := min(b.N-offset, 1<<19)
		f, err := open(path, maxBytes, 5)
		if err != nil {
			b.Fatal(err)
		}
		var wg sync.WaitGroup
		start := make(chan struct{})
		// RunParallel scales by GOMAXPROCS. Use fixed workers instead.
		for i := range workers {
			times := latency[offset+i*count/workers : offset+(i+1)*count/workers]
			wg.Go(func() {
				<-start
				for j := range times {
					begin := time.Now()
					n, err := f.Write(record)
					times[j] = time.Since(begin)
					if err != nil || n != len(record) {
						b.Errorf("Write = %d, %v", n, err)
						return
					}
				}
			})
		}
		b.StartTimer()
		close(start)
		wg.Wait()
		err = f.Close()
		b.StopTimer()
		if err != nil {
			b.Fatal(err)
		}
		if err := os.Remove(path); err != nil {
			b.Fatal(err)
		}
		offset += count
	}
	slices.Sort(latency)
	for _, p := range []int{500, 990, 999} {
		b.ReportMetric(float64(latency[(b.N*p-1)/1000]), fmt.Sprintf("p%g-ns", float64(p)/10))
	}
}

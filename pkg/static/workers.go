package static

import (
	"runtime"
	"sync"
)

// Limit concurrent file buffers, deflate writers and open files even on
// machines with a large GOMAXPROCS.
func workerCount(n int) int {
	return min(n, runtime.GOMAXPROCS(0), 8)
}

// runWorkers assigns indices in order. After an error, finish in-flight work
// and report the first failing index, independent of completion order.
func runWorkers(n, workers int, work func(worker, index int) error) (int, error) {
	var mu sync.Mutex
	next, count := 0, n
	var first error
	var wg sync.WaitGroup
	for worker := range workers {
		wg.Go(func() {
			for {
				mu.Lock()
				if next >= count {
					mu.Unlock()
					return
				}
				i := next
				next++
				mu.Unlock()

				if err := work(worker, i); err != nil {
					mu.Lock()
					if i < count {
						count, first = i, err
					}
					mu.Unlock()
					return
				}
			}
		})
	}
	wg.Wait()
	return count, first
}

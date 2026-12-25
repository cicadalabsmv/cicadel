package cache_test

import (
	"sync"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/cache"
	"github.com/cicadalabsmv/cicadel/pkg/cache/cachetest"
)

func TestMemoryBackendConformance(t *testing.T) {
	cachetest.Run(t, func(t *testing.T) (cache.Backend, func(time.Duration)) {
		t.Helper()
		b, err := cache.NewMemoryBackend(1024, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		var mu sync.Mutex
		now := time.Unix(1_700_000_000, 0)
		cache.SetMemoryBackendClockForTest(b, func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return now
		})
		advance := func(d time.Duration) {
			mu.Lock()
			now = now.Add(d)
			mu.Unlock()
		}
		return b, advance
	})
}

package redis

import (
	"fmt"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/cache"
)

func batchKeys(n int) []string {
	keys := make([]string, n)
	for i := range keys {
		keys[i] = fmt.Sprintf("key-%d", i)
	}
	return keys
}

func BenchmarkClientGetMany(b *testing.B) {
	for _, n := range []int{100, 1000} {
		for _, kib := range []int{1, 16, 64} {
			b.Run(fmt.Sprintf("%d/%dKiB", n, kib), func(b *testing.B) {
				backend, _ := open(b, "bench:")
				reg, err := cache.NewRegistry(map[string]cache.Alias{
					"a": {Backend: backend, Namespace: "bench", Version: "1"},
				})
				if err != nil {
					b.Fatal(err)
				}
				client, err := reg.Lookup("a")
				if err != nil {
					b.Fatal(err)
				}
				keys := batchKeys(n)
				value := make([]byte, kib*1024)
				items := make(map[string][]byte, n)
				for _, key := range keys {
					items[key] = value
				}
				if err := client.SetMany(b.Context(), items, time.Hour); err != nil {
					b.Fatal(err)
				}
				b.SetBytes(int64(n * len(value)))
				for b.Loop() {
					got, err := client.GetMany(b.Context(), keys)
					if err != nil || len(got) != n {
						b.Fatalf("GetMany returned %d keys: %v", len(got), err)
					}
				}
			})
		}
	}
}

func BenchmarkDeleteMany(b *testing.B) {
	for _, n := range []int{100, 1000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			backend, server := open(b, "bench:")
			keys := batchKeys(n)
			if err := backend.Ping(b.Context()); err != nil {
				b.Fatal(err)
			}
			for b.Loop() {
				b.StopTimer()
				for _, key := range keys {
					if err := server.Set("bench:"+key, "value"); err != nil {
						b.Fatal(err)
					}
				}
				b.StartTimer()
				if err := backend.DeleteMany(b.Context(), keys); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

package cache

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"testing"
	"time"
)

func TestBoundedTTL(t *testing.T) {
	c, _ := NewMemory(1, 10)
	now := time.Now()
	c.now = func() time.Time { return now }
	b := []byte("one")
	c.Set("one", b, time.Second)
	b[0] = 'x'
	v, _ := c.Get("one")
	if string(v) != "one" {
		t.Fatal("caller mutated cache")
	}
	c.Set("two", []byte("two"), time.Second)
	if _, ok := c.Get("one"); ok {
		t.Fatal("capacity exceeded")
	}
	now = now.Add(time.Second)
	if _, ok := c.Get("two"); ok {
		t.Fatal("expired item returned")
	}
}

func TestMemoryShardedCapacityBound(t *testing.T) {
	const capacity = 1000
	c, err := NewMemory(capacity, 64)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 2500 {
		if err := c.Set(fmt.Sprintf("k-%d", i), []byte("val"), time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	total := 0
	for i := range c.shards {
		c.shards[i].mu.RLock()
		if len(c.shards[i].items) > c.shards[i].capacity {
			t.Fatalf("shard %d exceeded capacity: %d > %d", i, len(c.shards[i].items), c.shards[i].capacity)
		}
		total += len(c.shards[i].items)
		c.shards[i].mu.RUnlock()
	}
	if total > capacity {
		t.Fatalf("total items %d exceeded capacity %d", total, capacity)
	}
}

func BenchmarkMemoryGetParallel(b *testing.B) {
	c, _ := NewMemory(10000, 1<<20)
	keys := make([]string, 10000)
	val := make([]byte, 256)
	for i := range keys {
		keys[i] = fmt.Sprintf("key-%05d", i)
		_ = c.Set(keys[i], val, time.Minute)
	}
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			_, _ = c.Get(keys[i%len(keys)])
			i++
		}
	})
}

func BenchmarkMemorySetAtCapacity(b *testing.B) {
	c, _ := NewMemory(10000, 1<<20)
	val := make([]byte, 128)
	for i := range 10000 {
		_ = c.Set(fmt.Sprintf("seed-%05d", i), val, time.Minute)
	}
	keys := make([]string, 1024)
	for i := range keys {
		keys[i] = fmt.Sprintf("hot-%04d", i)
	}
	b.ResetTimer()
	for i := range b.N {
		_ = c.Set(keys[i&1023], val, time.Minute)
	}
}

func BenchmarkMemorySetMany(b *testing.B) {
	c, _ := NewMemory(10000, 1<<20)
	val := make([]byte, 64)
	for i := range 10000 {
		_ = c.Set(fmt.Sprintf("seed-%05d", i), val, time.Minute)
	}
	batch := make(map[string][]byte, 100)
	for i := range 100 {
		batch[fmt.Sprintf("batch-%03d", i)] = val
	}
	b.ResetTimer()
	for range b.N {
		_ = c.SetMany(batch, time.Minute)
	}
}

func BenchmarkClientGetSetMemory(b *testing.B) {
	mb, _ := NewMemoryBackend(10000, 1<<20)
	reg, _ := NewRegistry(map[string]Alias{"default": {Backend: mb, Namespace: "app", Version: "1"}})
	client, _ := reg.Lookup("default")
	ctx := context.Background()
	val := make([]byte, 4096)
	_ = client.Set(ctx, "page:/home", val, time.Minute)
	b.ResetTimer()
	for range b.N {
		_, _, _ = client.Get(ctx, "page:/home")
	}
}

func TestMemoryCounterReadAndReplace(t *testing.T) {
	for _, capacity := range []int{2, 1000} {
		m, _ := NewMemory(capacity, 20)
		if err := m.Set("a", []byte("+004"), time.Minute); err != nil {
			t.Fatal(err)
		}
		if n, err := m.Increment("a", -12, time.Hour); err != nil || n != -8 {
			t.Fatal(n, err)
		}
		v, ok := m.Get("a")
		if !ok || string(v) != "-8" {
			t.Fatalf("Get: %q, %v", v, ok)
		}
		v[0] = 'X'
		batch := m.GetMany([]string{"a"})
		if string(batch["a"]) != "-8" {
			t.Fatal(batch)
		}
		batch["a"][0] = 'X'
		if n, err := m.Increment("a", 8, time.Hour); err != nil || n != 0 {
			t.Fatal(n, err)
		}
		if v, ok := m.Get("a"); !ok || string(v) != "0" {
			t.Fatal(string(v), ok)
		}
		if err := m.SetMany(map[string][]byte{"a": []byte("text")}, time.Minute); err != nil {
			t.Fatal(err)
		}
		if _, err := m.Increment("a", 1, time.Hour); err == nil {
			t.Fatal("incremented text")
		}
		if v, _ := m.Get("a"); string(v) != "text" {
			t.Fatal(string(v))
		}
	}
}

func TestMemoryCounterBounds(t *testing.T) {
	for _, tt := range []struct {
		size         int
		start, delta int64
	}{
		{20, math.MaxInt64, 1}, {20, math.MinInt64, -1},
		{19, 0, math.MinInt64}, {2, 99, 1}, {2, -9, -1}, {1, 0, -1},
	} {
		m, _ := NewMemory(1, tt.size)
		if _, err := m.Increment("a", tt.start, time.Minute); err != nil {
			t.Fatal(tt, err)
		}
		if _, err := m.Increment("a", tt.delta, time.Minute); err == nil {
			t.Fatal("invalid increment accepted", tt)
		}
		if v, ok := m.Get("a"); !ok || string(v) != strconv.FormatInt(tt.start, 10) {
			t.Fatalf("%+v changed value to %q", tt, v)
		}
	}
}

func TestMemoryCounterFIFO(t *testing.T) {
	m, _ := NewMemory(2, 2)
	for _, key := range []string{"a", "b", "a"} {
		if _, err := m.Increment(key, 1, time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := m.Increment("overflow", 100, time.Minute); err == nil {
		t.Fatal("oversize counter inserted")
	}
	if v, _ := m.Get("a"); string(v) != "2" {
		t.Fatal("failed write evicted oldest")
	}
	if err := m.Set("c", []byte("ok"), time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.Get("a"); ok {
		t.Fatal("increment moved oldest entry")
	}
	if v, _ := m.Get("b"); string(v) != "1" {
		t.Fatal("newer entry evicted")
	}
	if v, _ := m.Get("c"); string(v) != "ok" {
		t.Fatal("reused entry retained counter")
	}
}

func BenchmarkMemoryIncrementParallel(b *testing.B) {
	m, _ := NewMemory(10000, 128)
	keys := make([]string, 1000)
	for i := range keys {
		keys[i] = strconv.Itoa(i)
	}
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for i := 0; pb.Next(); i++ {
			if _, err := m.Increment(keys[i%len(keys)], 1, time.Hour); err != nil {
				b.Error(err)
				return
			}
		}
	})
}

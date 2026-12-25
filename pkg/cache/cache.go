// Package cache provides a bounded, process-local TTL cache. It is not a session store.
package cache

import (
	"fmt"
	"hash/maphash"
	"math"
	"strconv"
	"sync"
	"time"
)

const (
	maxShards          = 64
	minShardedCapacity = 256
	maxExpireSample    = 8
)

type cacheEntry struct {
	key        string
	value      []byte
	count      int64
	counter    bool
	expires    time.Time
	prev, next *cacheEntry
}

type memoryShard struct {
	mu       sync.RWMutex
	items    map[string]*cacheEntry
	head     *cacheEntry // oldest written entry
	tail     *cacheEntry // newest written entry
	capacity int
}

type Memory struct {
	shards       []memoryShard
	seed         maphash.Seed
	shardMask    uint64
	capacity     int
	maxBytes     int
	counterLimit uint64 // exclusive positive decimal bound, zero if all int64 values fit
	now          func() time.Time
}

func NewMemory(capacity, maxValueBytes int) (*Memory, error) {
	if capacity < 1 || maxValueBytes < 1 {
		return nil, fmt.Errorf("cache limits must be positive")
	}
	numShards := 1
	if capacity >= minShardedCapacity {
		for numShards < maxShards && capacity/(numShards*2) >= 16 {
			numShards *= 2
		}
	}
	shards := make([]memoryShard, numShards)
	base := capacity / numShards
	rem := capacity % numShards
	for i := range shards {
		capI := base
		if i < rem {
			capI++
		}
		shards[i] = memoryShard{
			items:    make(map[string]*cacheEntry),
			capacity: capI,
		}
	}
	var counterLimit uint64
	if maxValueBytes < 20 {
		counterLimit = 1
		for range maxValueBytes {
			counterLimit *= 10
		}
	}
	return &Memory{
		counterLimit: counterLimit,
		seed:         maphash.MakeSeed(),
		shards:       shards,
		shardMask:    uint64(numShards - 1),
		capacity:     capacity,
		maxBytes:     maxValueBytes,
		now:          time.Now,
	}, nil
}

func (c *Memory) shard(key string) *memoryShard {
	if c.shardMask == 0 {
		return &c.shards[0]
	}
	return &c.shards[maphash.String(c.seed, key)&c.shardMask]
}

func (s *memoryShard) unlink(e *cacheEntry) {
	if e.prev != nil {
		e.prev.next = e.next
	} else {
		s.head = e.next
	}
	if e.next != nil {
		e.next.prev = e.prev
	} else {
		s.tail = e.prev
	}
	e.prev = nil
	e.next = nil
}

func (s *memoryShard) pushBack(e *cacheEntry) {
	e.prev = s.tail
	e.next = nil
	if s.tail != nil {
		s.tail.next = e
	} else {
		s.head = e
	}
	s.tail = e
}

func (s *memoryShard) remove(e *cacheEntry) {
	s.unlink(e)
	delete(s.items, e.key)
}

// store writes key while s.mu is write-locked, lazily purging expired entries
// from the oldest end of the queue and evicting the oldest entry in O(1) when
// at capacity. It takes ownership of value.
func (s *memoryShard) store(key string, value []byte, ttl time.Duration, now time.Time) *cacheEntry {
	expires := now.Add(ttl)
	if e, ok := s.items[key]; ok {
		e.value = value
		e.counter = false
		e.expires = expires
		if e != s.tail {
			s.unlink(e)
			s.pushBack(e)
		}
		return e
	}
	var e *cacheEntry
	for i := 0; i < maxExpireSample && s.head != nil; i++ {
		if now.Before(s.head.expires) {
			break
		}
		e = s.head
		s.remove(e)
	}
	if len(s.items) >= s.capacity && s.head != nil {
		e = s.head
		s.remove(e)
	}
	// No entry pointers escape the shard lock. Recycle an evicted node.
	if e == nil {
		e = new(cacheEntry)
	}
	*e = cacheEntry{
		key:     key,
		value:   value,
		expires: expires,
	}
	s.items[key] = e
	s.pushBack(e)
	return e
}

func (c *Memory) Set(key string, value []byte, ttl time.Duration) error {
	if key == "" || len(key) > 1024 || len(value) > c.maxBytes || ttl <= 0 {
		return fmt.Errorf("invalid cache key, size or TTL")
	}
	s := c.shard(key)
	s.mu.Lock()
	s.store(key, append([]byte(nil), value...), ttl, c.now())
	s.mu.Unlock()
	return nil
}

// Increment atomically adds delta to the decimal integer stored at key and
// returns the new value. A missing or expired key starts from zero and expires
// after ttl; an existing key keeps its expiry, which suits fixed-window
// counters. It fails without changing the entry on invalid decimal input,
// int64 overflow or a result exceeding the configured byte limit.
func (c *Memory) Increment(key string, delta int64, ttl time.Duration) (int64, error) {
	if key == "" || len(key) > 1024 || ttl <= 0 {
		return 0, fmt.Errorf("invalid cache key or TTL")
	}
	s := c.shard(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	now := c.now()
	e := s.items[key]
	live := e != nil && now.Before(e.expires)
	n := delta
	if live {
		prev := e.count
		if !e.counter {
			var err error
			prev, err = strconv.ParseInt(string(e.value), 10, 64)
			if err != nil {
				return 0, fmt.Errorf("cache value at key is not an integer counter")
			}
		}
		if (delta > 0 && prev > math.MaxInt64-delta) || (delta < 0 && prev < math.MinInt64-delta) {
			return 0, fmt.Errorf("cache counter overflow")
		}
		n += prev
	}
	// The minus sign consumes one byte. Convert before negating so
	// the magnitude of MinInt64 is representable.
	if limit := c.counterLimit; limit != 0 && ((n >= 0 && uint64(n) >= limit) || (n < 0 && -uint64(n) >= limit/10)) {
		return 0, fmt.Errorf("cache counter exceeds value size limit")
	}
	if !live {
		e = s.store(key, nil, ttl, now)
	}
	e.value = nil
	e.count = n
	e.counter = true
	return n, nil
}

func (e *cacheEntry) copyValue() []byte {
	if e.counter {
		return strconv.AppendInt(nil, e.count, 10)
	}
	return append([]byte(nil), e.value...)
}

func (c *Memory) Get(key string) ([]byte, bool) {
	s := c.shard(key)
	s.mu.RLock()
	e, ok := s.items[key]
	if !ok {
		s.mu.RUnlock()
		return nil, false
	}
	if c.now().Before(e.expires) {
		out := e.copyValue()
		s.mu.RUnlock()
		return out, true
	}
	s.mu.RUnlock()

	s.mu.Lock()
	if e, ok = s.items[key]; ok && !c.now().Before(e.expires) {
		s.remove(e)
	}
	s.mu.Unlock()
	return nil, false
}

func (c *Memory) Delete(key string) {
	s := c.shard(key)
	s.mu.Lock()
	if e, ok := s.items[key]; ok {
		s.remove(e)
	}
	s.mu.Unlock()
}

// Add atomically stores value at key for ttl only if key is absent or expired.
// It returns true when the value was stored and false if an unexpired entry
// already exists.
func (c *Memory) Add(key string, value []byte, ttl time.Duration) (bool, error) {
	if key == "" || len(key) > 1024 || len(value) > c.maxBytes || ttl <= 0 {
		return false, fmt.Errorf("invalid cache key, size or TTL")
	}
	s := c.shard(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	now := c.now()
	if e, ok := s.items[key]; ok && now.Before(e.expires) {
		return false, nil
	}
	s.store(key, append([]byte(nil), value...), ttl, now)
	return true, nil
}

// Touch refreshes the expiry of an existing unexpired entry to ttl from now.
// It returns true if the key was present and updated, or false if missing or expired.
func (c *Memory) Touch(key string, ttl time.Duration) (bool, error) {
	if key == "" || len(key) > 1024 || ttl <= 0 {
		return false, fmt.Errorf("invalid cache key or TTL")
	}
	s := c.shard(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	now := c.now()
	e, ok := s.items[key]
	if !ok {
		return false, nil
	}
	if !now.Before(e.expires) {
		s.remove(e)
		return false, nil
	}
	e.expires = now.Add(ttl)
	return true, nil
}

// GetMany returns copies of all present, unexpired values for keys.
func (c *Memory) GetMany(keys []string) map[string][]byte {
	out := make(map[string][]byte, len(keys))
	if len(keys) == 0 {
		return out
	}
	if c.shardMask == 0 {
		s := &c.shards[0]
		s.mu.RLock()
		now := c.now()
		var expired []string
		for _, key := range keys {
			e, ok := s.items[key]
			if !ok {
				continue
			}
			if !now.Before(e.expires) {
				expired = append(expired, key)
				continue
			}
			out[key] = e.copyValue()
		}
		s.mu.RUnlock()
		if len(expired) > 0 {
			s.mu.Lock()
			now := c.now()
			for _, key := range expired {
				if e, ok := s.items[key]; ok && !now.Before(e.expires) {
					s.remove(e)
				}
			}
			s.mu.Unlock()
		}
		return out
	}
	for _, key := range keys {
		if v, ok := c.Get(key); ok {
			out[key] = v
		}
	}
	return out
}

// SetMany stores all items with ttl. All keys, sizes, and ttl are validated
// before mutating the cache.
func (c *Memory) SetMany(items map[string][]byte, ttl time.Duration) error {
	if ttl <= 0 {
		return fmt.Errorf("invalid cache key, size or TTL")
	}
	for k, v := range items {
		if k == "" || len(k) > 1024 || len(v) > c.maxBytes {
			return fmt.Errorf("invalid cache key, size or TTL")
		}
	}
	if len(items) == 0 {
		return nil
	}
	if c.shardMask == 0 {
		s := &c.shards[0]
		s.mu.Lock()
		now := c.now()
		for k, v := range items {
			s.store(k, append([]byte(nil), v...), ttl, now)
		}
		s.mu.Unlock()
		return nil
	}
	for k, v := range items {
		s := c.shard(k)
		s.mu.Lock()
		s.store(k, append([]byte(nil), v...), ttl, c.now())
		s.mu.Unlock()
	}
	return nil
}

// DeleteMany removes all specified keys. Missing keys are ignored.
func (c *Memory) DeleteMany(keys []string) {
	if len(keys) == 0 {
		return
	}
	if c.shardMask == 0 {
		s := &c.shards[0]
		s.mu.Lock()
		for _, k := range keys {
			if e, ok := s.items[k]; ok {
				s.remove(e)
			}
		}
		s.mu.Unlock()
		return
	}
	for _, k := range keys {
		c.Delete(k)
	}
}

// Store is the application boundary for replaceable cache backends.
// Network-backed implementations should expose their operational errors through
// an application-specific adapter rather than treating this as a session store.
type Store interface {
	Get(string) ([]byte, bool)
	Set(string, []byte, time.Duration) error
	Delete(string)
}

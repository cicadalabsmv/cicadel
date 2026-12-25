package redirects

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/cache"
)

const (
	maxSnapshotRows = 1024
	maxPathBytes    = 4096
)

// A complete index contains only validated active rules. When the table is
// too large, remember that decision for one TTL and use indexed point queries
// with a private, bounded miss cache instead.
type pathIndex struct {
	expires time.Time
	rows    map[string]Redirect
	misses  *cache.Memory
}

// Service copies made by WithDB share invalidation. Never hold mu over I/O.
// writes orders publication to a shared backend against post-commit deletes.
type lookupState struct {
	mu     sync.Mutex
	writes sync.RWMutex
	index  *pathIndex
	calls  map[string]*lookupCall
}

type lookupCall struct {
	done    chan struct{}
	cancel  context.CancelFunc
	waiters int
	index   *pathIndex
	row     *Redirect
	err     error
}

// Resolve returns a private copy of a validated active rule. Concurrent
// lookups share work, but each caller may cancel independently.
func (s *Service) Resolve(ctx context.Context, path string) (*Redirect, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if s.direct {
		if validateOldPath(path) != "" {
			return nil, false, nil
		}
		row, err := s.query(ctx, path)
		return row, row != nil, err
	}

	var idx *pathIndex
	if s.cacheTTL > 0 {
		idx = s.lookups.current()
		if idx != nil && idx.rows != nil {
			return idx.find(path)
		}
	}
	if validateOldPath(path) != "" {
		return nil, false, nil
	}
	if s.cacheTTL > 0 && idx == nil {
		// The empty key cannot be a valid path. Refresh once for all callers.
		call, err := s.join(ctx, "", nil)
		if err != nil {
			return nil, false, err
		}
		idx = call.index
		if idx.rows != nil {
			return idx.find(path)
		}
	}
	if idx != nil {
		if _, ok := idx.misses.Get(path); ok {
			return nil, false, nil
		}
		if row := s.cached(ctx, path); row != nil {
			return row, true, nil
		}
	}
	call, err := s.join(ctx, path, idx)
	if err != nil || call.row == nil {
		return nil, false, err
	}
	row := *call.row
	return &row, true, nil
}

func (state *lookupState) current() *pathIndex {
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.index != nil && time.Now().Before(state.index.expires) {
		return state.index
	}
	return nil
}

// join keeps the query alive only while at least one caller still needs it.
// The initiating request has no special ownership of the query deadline.
func (s *Service) join(ctx context.Context, key string, idx *pathIndex) (*lookupCall, error) {
	state := s.lookups
	state.mu.Lock()
	if key == "" && state.index != nil && time.Now().Before(state.index.expires) {
		// Another caller finished a refresh after our initial read.
		current := state.index
		state.mu.Unlock()
		return &lookupCall{index: current}, nil
	}
	call := state.calls[key]
	if call == nil {
		call = &lookupCall{done: make(chan struct{})}
		if state.calls == nil {
			state.calls = make(map[string]*lookupCall)
		}
		state.calls[key] = call
		// A caller that cannot cancel can run the work inline.
		if ctx.Done() == nil {
			call.waiters++
			state.mu.Unlock()
			s.lookup(ctx, key, idx, call)
			return call, call.err
		}
		work, cancel := context.WithCancel(context.WithoutCancel(ctx))
		call.cancel = cancel
		go func() {
			defer cancel()
			s.lookup(work, key, idx, call)
		}()
	}
	call.waiters++
	state.mu.Unlock()

	select {
	case <-ctx.Done():
		state.mu.Lock()
		call.waiters--
		if call.waiters == 0 && call.cancel != nil {
			if state.calls[key] == call {
				delete(state.calls, key)
			}
			call.cancel()
		}
		state.mu.Unlock()
		return nil, ctx.Err()
	case <-call.done:
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return call, call.err
	}
}

func (idx *pathIndex) find(path string) (*Redirect, bool, error) {
	row, ok := idx.rows[path]
	if !ok {
		return nil, false, nil
	}
	return &row, true, nil
}

func (s *Service) lookup(ctx context.Context, key string, index *pathIndex, call *lookupCall) {
	if key == "" {
		call.index, call.err = s.loadIndex(ctx)
	} else {
		call.row, call.err = s.lookupPath(ctx, key, index, call)
	}
	state := s.lookups
	state.mu.Lock()
	// A committed write or the last waiter leaving detaches the old call.
	if state.calls[key] == call {
		delete(state.calls, key)
		if call.index != nil {
			state.index = call.index
		}
	}
	close(call.done)
	state.mu.Unlock()
}

func (s *Service) loadIndex(ctx context.Context) (*pathIndex, error) {
	expires := time.Now().Add(s.cacheTTL)
	var rows []Redirect
	// Bound both the row count and the amount of untrusted text transferred.
	// LEFT counts characters, so a truncated value always exceeds the byte
	// limit below and causes a fallback, never a truncated redirect.
	err := s.db.WithContext(ctx).
		Select("id, active, status_code, created_at, updated_at, left(old_path, ?) AS old_path, left(new_path, ?) AS new_path", maxPathBytes+1, maxPathBytes+1).
		Where("active = ?", true).Limit(maxSnapshotRows + 1).Find(&rows).Error
	if err != nil {
		return nil, err
	}
	idx := &pathIndex{expires: expires}
	if len(rows) <= maxSnapshotRows {
		idx.rows = make(map[string]Redirect, len(rows))
		for _, r := range rows {
			if len(r.OldPath) > maxPathBytes || len(r.NewPath) > maxPathBytes {
				idx.rows = nil
				break
			}
			if s.Validate(r) == nil {
				idx.rows[r.OldPath] = r
			}
		}
	}
	if idx.rows == nil {
		idx.misses, err = cache.NewMemory(1024, 1)
	}
	return idx, err
}

func (s *Service) query(ctx context.Context, path string) (*Redirect, error) {
	var row Redirect
	// The unique old_path index guarantees at most one matching row.
	result := s.db.WithContext(ctx).Where("active AND old_path = ?", path).Find(&row)
	if result.Error != nil || result.RowsAffected == 0 {
		return nil, result.Error
	}
	if err := s.Validate(row); err != nil {
		return nil, err
	}
	return &row, nil
}

// Client keys are already hashed. Skip oversized keys without truncation.
func cacheKey(path string) string {
	const prefix = "redirects:v2:"
	if len(path) > 1024-len(prefix) {
		return ""
	}
	return prefix + path
}

func (s *Service) cached(ctx context.Context, path string) *Redirect {
	key := cacheKey(path)
	if s.cache == nil || key == "" {
		return nil
	}
	raw, ok, err := s.cache.Get(ctx, key)
	if err != nil && ctx.Err() == nil {
		slog.WarnContext(ctx, "redirects: cache get failed", "error", err)
	}
	if !ok || err != nil {
		return nil
	}
	var row Redirect
	if json.Unmarshal(raw, &row) != nil || !row.Active || row.OldPath != path || s.Validate(row) != nil {
		return nil
	}
	return &row
}

func (s *Service) lookupPath(ctx context.Context, path string, idx *pathIndex, call *lookupCall) (*Redirect, error) {
	row, err := s.query(ctx, path)
	if err != nil || idx == nil {
		return row, err
	}
	if row == nil {
		if len(path) <= 1024 {
			_ = idx.misses.Set(strings.Clone(path), nil, s.cacheTTL)
		}
	} else if key := cacheKey(path); s.cache != nil && key != "" {
		s.store(ctx, path, key, row, call)
	}
	return row, nil
}

func (s *Service) store(ctx context.Context, path, key string, row *Redirect, call *lookupCall) {
	data, err := json.Marshal(row)
	if err != nil {
		return
	}
	state := s.lookups
	state.writes.RLock()
	defer state.writes.RUnlock()
	state.mu.Lock()
	current := state.calls[path] == call
	state.mu.Unlock()
	if current {
		if err := s.cache.Set(ctx, key, data, s.cacheTTL); err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "redirects: cache set failed", "error", err)
		}
	}
}

func (s *Service) invalidate(ctx context.Context, paths []string) error {
	state := s.lookups
	state.writes.Lock()
	defer state.writes.Unlock()
	state.mu.Lock()
	state.index = nil
	state.calls = nil
	state.mu.Unlock()
	if s.cache == nil {
		return nil
	}
	seen := make(map[string]bool, len(paths))
	var first error
	for _, p := range paths {
		if key := cacheKey(p); key != "" && !seen[key] {
			seen[key] = true
			if err := s.cache.Delete(ctx, key); err != nil && first == nil {
				first = err
			}
		}
	}
	return first
}

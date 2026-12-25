package observability

import (
	"context"
	"sync"
	"time"
)

// AliasQueryStats records redacted query summaries independently per alias.
type AliasQueryStats struct {
	mu    sync.Mutex
	stats map[string]*QueryStats
}

func NewAliasQueryStats() *AliasQueryStats { return &AliasQueryStats{stats: map[string]*QueryStats{}} }

func (a *AliasQueryStats) Record(alias string, duration time.Duration, rows int64, slow, failed bool) {
	if a == nil {
		return
	}
	a.mu.Lock()
	if a.stats == nil {
		a.stats = map[string]*QueryStats{}
	}
	stats := a.stats[alias]
	if stats == nil {
		stats = &QueryStats{}
		a.stats[alias] = stats
	}
	a.mu.Unlock()
	stats.Record(duration, rows, slow, failed)
}

func (a *AliasQueryStats) Snapshot() map[string]QuerySummary {
	result := map[string]QuerySummary{}
	if a == nil {
		return result
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for alias, stats := range a.stats {
		result[alias] = stats.Snapshot()
	}
	return result
}

type aliasStatsKey struct{}

func WithAliasQueryStats(ctx context.Context, stats *AliasQueryStats) context.Context {
	return context.WithValue(ctx, aliasStatsKey{}, stats)
}
func AliasQueryStatsFrom(ctx context.Context) (*AliasQueryStats, bool) {
	stats, ok := ctx.Value(aliasStatsKey{}).(*AliasQueryStats)
	return stats, ok && stats != nil
}

package observability_test

import (
	"context"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/observability"
	"gorm.io/gorm/logger"
)

func TestAliasQueryStatsSeparateSilentQueries(t *testing.T) {
	stats := observability.NewAliasQueryStats()
	ctx := observability.WithAliasQueryStats(context.Background(), stats)
	for _, alias := range []string{"default", "replica", "replica"} {
		query := observability.NewAliasQueryLogger(nil, time.Second, alias).LogMode(logger.Silent)
		query.Trace(ctx, time.Now(), func() (string, int64) { return "secret SQL", 1 }, nil)
	}
	snapshot := stats.Snapshot()
	if snapshot["default"].Count != 1 || snapshot["replica"].Count != 2 {
		t.Fatal(snapshot)
	}
}

package jobs

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
)

// Run works jobs with config until ctx is cancelled, then stops gracefully:
// it stops fetching, lets running jobs finish within config.SoftStopTimeout
// (ten seconds when unset), then cancels their contexts and waits for them to
// return. It opens its own TLS-hardened pgx pool on databaseURL, which River
// needs for LISTEN/NOTIFY and leader election; use a direct or session-pooled
// connection, not transaction-mode PgBouncer.
func Run(ctx context.Context, databaseURL string, config *river.Config) error {
	if strings.TrimSpace(databaseURL) == "" {
		return fmt.Errorf("DATABASE_URL is required to run job workers")
	}
	if config == nil {
		return fmt.Errorf("job worker configuration is required")
	}
	c := *config
	if c.SoftStopTimeout <= 0 {
		c.SoftStopTimeout = 10 * time.Second
	}
	poolCfg, err := parsePoolConfig(databaseURL)
	if err != nil {
		return fmt.Errorf("job worker database configuration is invalid: %w", err)
	}
	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		return fmt.Errorf("job worker database configuration is invalid")
	}
	defer pool.Close()
	client, err := river.NewClient(riverpgxv5.New(pool), &c)
	if err != nil {
		return err
	}
	// The start context stays live during shutdown so Stop and
	// SoftStopTimeout decide when running jobs are cancelled.
	if err := client.Start(context.WithoutCancel(ctx)); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
	case <-client.Stopped():
		return fmt.Errorf("job worker stopped unexpectedly")
	}
	// Stop escalates to cancelling jobs after SoftStopTimeout; allow jobs a
	// further bounded interval to observe cancellation.
	stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.SoftStopTimeout+5*time.Second)
	defer cancel()
	return client.Stop(stop)
}

func parsePoolConfig(databaseURL string) (*pgxpool.Config, error) {
	return database.ParsePoolConfig(databaseURL)
}

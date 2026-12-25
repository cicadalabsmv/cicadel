package database

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"
)

type pingConnector struct {
	driver.Connector
	ping func(context.Context) error
}

type pingConn struct {
	driver.Conn
	ping func(context.Context) error
}

func (c pingConnector) Connect(context.Context) (driver.Conn, error) {
	return pingConn{ping: c.ping}, nil
}
func (c pingConn) Ping(ctx context.Context) error { return c.ping(ctx) }
func (pingConn) Close() error                     { return nil }

func pingDB(t *testing.T, ping func(context.Context) error) *gorm.DB {
	t.Helper()
	db := sql.OpenDB(pingConnector{ping: ping})
	t.Cleanup(func() { db.Close() })
	return &gorm.DB{Config: &gorm.Config{ConnPool: db}}
}

func TestAliasesHealthOrderedFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	first := errors.New("first failure")
	laterFailed := make(chan struct{})
	blocked := make(chan struct{})
	stopped := make(chan struct{})
	a := &Aliases{handles: map[string]*gorm.DB{
		"a": pingDB(t, func(context.Context) error { return nil }),
		"b": pingDB(t, func(ctx context.Context) error {
			// Both later pings must be in flight before b can fail.
			for _, ch := range []chan struct{}{laterFailed, blocked} {
				select {
				case <-ch:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return first
		}),
		"c": pingDB(t, func(context.Context) error {
			close(laterFailed)
			return errors.New("later failure")
		}),
		"d": pingDB(t, func(ctx context.Context) error {
			close(blocked)
			<-ctx.Done()
			close(stopped)
			return ctx.Err()
		}),
	}}
	got, err := a.Health(ctx)
	if _, ok := got["a"]; !ok || len(got) != 1 || !errors.Is(err, first) || !strings.Contains(err.Error(), `alias "b"`) {
		t.Fatalf("health = %v, %v", got, err)
	}
	select {
	case <-stopped:
	case <-ctx.Done():
		t.Fatal("outstanding ping was not canceled")
	}
}

func TestAliasesHealthConcurrent(t *testing.T) {
	a := &Aliases{handles: make(map[string]*gorm.DB)}
	for _, name := range []string{"default", "replica", "other"} {
		a.handles[name] = pingDB(t, func(ctx context.Context) error { return ctx.Err() })
	}
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Go(func() {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if i%2 == 0 {
				cancel()
			}
			got, err := a.Health(ctx)
			if i%2 == 0 {
				if len(got) != 0 || !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), `alias "default"`) {
					t.Errorf("canceled health = %v, %v", got, err)
				}
			} else if len(got) != 3 || err != nil {
				t.Errorf("health = %v, %v", got, err)
			}
		})
	}
	wg.Wait()
}

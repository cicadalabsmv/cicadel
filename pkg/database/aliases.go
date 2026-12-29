package database

import (
	"context"
	"fmt"
	"sort"
	"sync"

	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"gorm.io/gorm"
)

// Aliases owns a set of PostgreSQL pools. Close it when the application stops.
type Aliases struct {
	handles map[string]*gorm.DB
	router  Router
}

// Router selects declared aliases for operations identified by app and model.
// Empty results select default.
type Router interface {
	ReadAlias(app, model string) string
	WriteAlias(app, model string) string
}

func (a *Aliases) WithRouter(router Router) *Aliases { a.router = router; return a }

// Read never escapes an existing transaction to a replica.
func (a *Aliases) Read(app, model string, tx *gorm.DB) (*gorm.DB, error) {
	if tx != nil {
		return tx, nil
	}
	name := "default"
	if a != nil && a.router != nil {
		if selected := a.router.ReadAlias(app, model); selected != "" {
			name = selected
		}
	}
	return a.For(name)
}

// Write keeps writes in an existing transaction's database.
func (a *Aliases) Write(app, model string, tx *gorm.DB) (*gorm.DB, error) {
	if tx != nil {
		return tx, nil
	}
	name := "default"
	if a != nil && a.router != nil {
		if selected := a.router.WriteAlias(app, model); selected != "" {
			name = selected
		}
	}
	return a.For(name)
}

// OpenAliases opens every configured alias through Open (applying TLS 1.3
// hardening to every pool). A partial failure closes pools already opened.
// The default alias uses the established DatabaseURL settings.
func OpenAliases(ctx context.Context, s settings.Settings) (*Aliases, error) {
	return openAliases(ctx, s, Open)
}

// OpenAliasesReadOnly opens every configured alias through OpenReadOnly so
// writes are rejected at the database level across all aliases.
func OpenAliasesReadOnly(ctx context.Context, s settings.Settings) (*Aliases, error) {
	return openAliases(ctx, s, OpenReadOnly)
}

func openAliases(ctx context.Context, s settings.Settings, opener func(context.Context, settings.Settings) (*gorm.DB, error)) (*Aliases, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	configs := s.DatabaseConfigs()
	names := make([]string, 0, len(configs))
	for name := range configs {
		names = append(names, name)
	}
	sort.Strings(names)
	a := &Aliases{handles: make(map[string]*gorm.DB, len(configs))}
	for _, name := range names {
		config := configs[name]
		one := s
		one.DatabaseURL, one.MaxOpenConns, one.MaxIdleConns, one.ConnMaxLifetime, one.ConnMaxIdleTime, one.SkipDefaultTransaction = config.URL, config.MaxOpenConns, config.MaxIdleConns, config.ConnMaxLifetime, config.ConnMaxIdleTime, config.SkipDefaultTransaction
		db, err := opener(ctx, one)
		if err != nil {
			_ = a.Close()
			return nil, fmt.Errorf("database alias %q: %w", name, err)
		}
		a.handles[name] = db
	}
	return a, nil
}

// For returns the GORM handle for a declared alias. It never switches a
// global connection or silently falls back to default.
func (a *Aliases) For(name string) (*gorm.DB, error) {
	if a == nil {
		return nil, fmt.Errorf("database aliases are not open")
	}
	db, ok := a.handles[name]
	if !ok {
		return nil, fmt.Errorf("undeclared database alias %q", name)
	}
	return db, nil
}

// Names returns configured aliases in stable order.
func (a *Aliases) Names() []string {
	if a == nil {
		return nil
	}
	names := make([]string, 0, len(a.handles))
	for name := range a.handles {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Health checks pools concurrently, reporting the first error in name order
// and the diagnostics for all aliases preceding it.
func (a *Aliases) Health(ctx context.Context) (map[string]PoolHealth, error) {
	names := a.Names()
	result := make(map[string]PoolHealth, len(names))

	// Ping the first alias inline, then wait in name order. Cancel
	// outstanding checks as soon as the first failure is known.
	type ping struct {
		done   sync.WaitGroup
		status PoolHealth
		err    error
	}
	var pending []ping
	if len(names) > 1 && ctx.Err() == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		defer cancel()
		pending = make([]ping, len(names))
		for i := 1; i < len(names); i++ {
			p := &pending[i]
			db := a.handles[names[i]]
			p.done.Go(func() {
				p.status, p.err = Health(ctx, db)
			})
		}
	}

	for i, name := range names {
		var status PoolHealth
		var err error
		if i == 0 || pending == nil {
			status, err = Health(ctx, a.handles[name])
		} else {
			p := &pending[i]
			p.done.Wait()
			status, err = p.status, p.err
		}
		if err != nil {
			return result, fmt.Errorf("database alias %q: %w", name, err)
		}
		result[name] = status
	}
	return result, nil
}

// Close releases all pools, including after an individual close error.
func (a *Aliases) Close() error {
	var first error
	for _, name := range a.Names() {
		if err := Close(a.handles[name]); err != nil && first == nil {
			first = fmt.Errorf("database alias %q: %w", name, err)
		}
	}
	return first
}

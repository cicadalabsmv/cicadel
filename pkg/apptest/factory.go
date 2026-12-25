package apptest

import (
	"sync/atomic"
	"testing"

	"gorm.io/gorm"
)

// Factory builds test models from typed defaults. Defaults receives a sequence
// number that starts at 1 and increases on every Build or Create, so unique
// columns can use it (fmt.Sprintf("user%d@example.com", n)). A Factory is safe
// for concurrent use; declare one per test or package-level for shared defaults.
type Factory[T any] struct {
	Defaults func(n int) T
	sequence atomic.Int64
}

// Next returns the next sequence number without building a model.
func (f *Factory[T]) Next() int { return int(f.sequence.Add(1)) }

// Build returns an unsaved model: defaults first, then overrides in order.
func (f *Factory[T]) Build(overrides ...func(*T)) T {
	var value T
	n := f.Next()
	if f.Defaults != nil {
		value = f.Defaults(n)
	}
	for _, override := range overrides {
		override(&value)
	}
	return value
}

// Create builds a model and inserts it with GORM, failing the test on error.
// Pass the database or transaction the code under test uses.
func (f *Factory[T]) Create(t testing.TB, db *gorm.DB, overrides ...func(*T)) *T {
	t.Helper()
	value := f.Build(overrides...)
	if err := db.WithContext(t.Context()).Create(&value).Error; err != nil {
		t.Fatalf("apptest: create %T: %v", value, err)
	}
	return &value
}

// CreateN creates count models with the same overrides.
func (f *Factory[T]) CreateN(t testing.TB, db *gorm.DB, count int, overrides ...func(*T)) []*T {
	t.Helper()
	values := make([]*T, 0, count)
	for range count {
		values = append(values, f.Create(t, db, overrides...))
	}
	return values
}

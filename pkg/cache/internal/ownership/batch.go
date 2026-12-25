// Package ownership identifies backends that return caller-owned batch values.
package ownership

import (
	"reflect"
	"sync"
)

var batchOwners sync.Map // reflect.Type -> struct{}

// RegisterBatch records a concrete backend whose GetMany returns independent
// copies of every hit. Register only first-party types during initialization.
func RegisterBatch[T any]() {
	batchOwners.Store(reflect.TypeFor[T](), struct{}{})
}

// OwnsBatch checks the exact type because a wrapper can override GetMany
// while inheriting all other methods from an embedded backend.
func OwnsBatch(backend any) bool {
	_, ok := batchOwners.Load(reflect.TypeOf(backend))
	return ok
}

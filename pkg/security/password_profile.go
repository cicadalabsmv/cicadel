package security

import (
	"flag"
	"sync/atomic"
)

var fastTestPasswordHashing atomic.Int64

// UseFastTestPasswordHashing reports whether an active apptest.StartProject
// harness has enabled the fast test-only password hashing profile inside a
// go test binary. It always returns false in production builds and outside
// StartProject harnesses.
func UseFastTestPasswordHashing() bool {
	return fastTestPasswordHashing.Load() > 0 && flag.Lookup("test.v") != nil
}

// EnableFastTestPasswordHashing enables the fast test-only password hashing
// profile for the lifetime of an active test harness and returns an idempotent
// restore function. Calls outside a go test binary are ignored (no-op).
func EnableFastTestPasswordHashing() func() {
	if flag.Lookup("test.v") == nil {
		return func() {}
	}
	fastTestPasswordHashing.Add(1)
	var restored atomic.Bool
	return func() {
		if restored.CompareAndSwap(false, true) {
			fastTestPasswordHashing.Add(-1)
		}
	}
}

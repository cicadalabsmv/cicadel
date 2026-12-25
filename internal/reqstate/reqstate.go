// Package reqstate carries a tiny per-request mutable slot installed by
// cicadel.Application so core packages such as urls can record per-request
// metadata without cloning http.Request or chaining extra context.WithValue
// allocations on every route dispatch.
package reqstate

import "context"

// Key is the context key for *State.
type Key struct{}

// State holds per-request mutable framework state populated synchronously on
// the request goroutine before downstream handlers run.
type State struct {
	RouteName string
}

// From returns the per-request State from ctx, or nil when the request was not
// served through a cicadel.Application.
func From(ctx context.Context) *State {
	st, _ := ctx.Value(Key{}).(*State)
	return st
}

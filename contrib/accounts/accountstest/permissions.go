package accountstest

import (
	"context"
	"testing"
)

type PermissionGranter interface {
	GrantUser(context.Context, int64, string) error
	DenyUser(context.Context, int64, string) error
}

// Grant gives a test user direct exact permissions through the real service.
// Cleanup removes them; each change uses the same session invalidation as production.
func Grant(t testing.TB, s PermissionGranter, userID int64, permissions ...string) {
	t.Helper()
	for _, permission := range permissions {
		if err := s.GrantUser(context.Background(), userID, permission); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for _, permission := range permissions {
			if err := s.DenyUser(context.Background(), userID, permission); err != nil {
				t.Error(err)
			}
		}
	})
}

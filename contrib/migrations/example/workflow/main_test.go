package main

import (
	"context"
	"io"
	"os"
	"testing"
)

func TestPostgresLifecycle(t *testing.T) {
	dsn := os.Getenv("CICADEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires PostgreSQL")
	}
	if err := run(context.Background(), dsn, t.TempDir(), io.Discard); err != nil {
		t.Fatal(err)
	}
}

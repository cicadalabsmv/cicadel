package main

import (
	"context"
	"testing"
)

func TestGenerationWithoutDatabase(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://unreachable.invalid:1/nonexistent")
	if err := run(context.Background(), []string{"migrations:makemigrations", "notes", "--dry-run"}); err != nil {
		t.Fatal(err)
	}
}

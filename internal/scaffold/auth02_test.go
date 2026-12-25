package scaffold

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

func TestAUTH02GeneratedHasherSetting(t *testing.T) {
	destination := filepath.Join(t.TempDir(), "application")
	if err := Project(destination, "example.com/auth02"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(destination, "project", "accounts.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`PreferredHasher\s*:\s*"argon2id"`).Match(data) {
		t.Fatal("generated project does not select Argon2id")
	}
	if !regexp.MustCompile(`StandardPasswordValidators\s*:\s*true`).Match(data) {
		t.Fatal("generated project does not enable standard password validators")
	}
}

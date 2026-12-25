package migrations

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestFieldsConsumer builds testdata/fieldsapp as a separate module using the
// core fields types with no CustomTypes registration: it generates the recorded
// migration and GORM GEN queries, then compiles and runs the consumer's tests,
// which apply the migration to PostgreSQL and round-trip every type through
// GORM and the generated queries. A subprocess keeps this module free of a
// direct import of the core fields package.
func TestFieldsConsumer(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a separate module")
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	err = filepath.WalkDir("testdata/fieldsapp", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel("testdata/fieldsapp", path)
		if entry.IsDir() {
			return os.MkdirAll(filepath.Join(dir, rel), 0o755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dir, rel), data, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	mod := "module example.com/fieldsapp\n\ngo 1.26.12\n\n" +
		"require (\n\tgithub.com/cicadalabsmv/cicadel v0.0.0\n\tgithub.com/cicadalabsmv/cicadel/contrib/migrations v0.0.0\n\tgithub.com/cicadalabsmv/cicadel/contrib/querygen v0.0.0\n)\n\n" +
		"replace github.com/cicadalabsmv/cicadel => " + root + "\n" +
		"replace github.com/cicadalabsmv/cicadel/contrib/migrations => " + filepath.Join(root, "contrib/migrations") + "\n" +
		"replace github.com/cicadalabsmv/cicadel/contrib/querygen => " + filepath.Join(root, "contrib/querygen") + "\n"
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(mod), 0o644); err != nil {
		t.Fatal(err)
	}
	// The test imports the generated query package, so it joins after generation.
	const testFile = "fieldsapp_test.go"
	source := filepath.Join(dir, testFile)
	parked := filepath.Join(t.TempDir(), testFile)
	if err := os.Rename(source, parked); err != nil {
		t.Fatal(err)
	}
	goCmd := func(args ...string) {
		t.Helper()
		cmd := exec.Command("go", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOWORK=off")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("fieldsapp go %v: %v\n%s", args, err, out)
		}
	}
	goCmd("mod", "tidy")
	goCmd("run", "./generate")
	if err := os.Rename(parked, source); err != nil {
		t.Fatal(err)
	}
	goCmd("mod", "tidy")
	goCmd("vet", "./...")
	goCmd("test", "-timeout=5m", "-count=1", "./...")
}

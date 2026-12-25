package migrations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLegacyReplacementFormatRemainsReadable(t *testing.T) {
	d := Definition{Name: "legacysquash", Directory: t.TempDir()}
	for _, name := range []string{"one", "two"} {
		if _, err := RecordData(d, "SELECT 1;", "SELECT 1;", Options{Name: name}); err != nil {
			t.Fatal(err)
		}
	}
	c, err := Load(d)
	if err != nil {
		t.Fatal(err)
	}
	r, err := makeReplacement(c, d.Name, 2, 1, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d.Directory, "00002_old.squash.json"), append(data, '\n'), 0644); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(d)
	if err != nil || len(loaded.Replacements()) != 1 || loaded.Replacements()[0].Format != 1 {
		t.Fatal(loaded, err)
	}
}

func TestMissingReplacementSourceDiagnosed(t *testing.T) {
	d := Definition{Name: "missingsquash", Directory: t.TempDir()}
	for _, name := range []string{"one", "two"} {
		if _, err := RecordData(d, "SELECT 1;", "SELECT 1;", Options{Name: name}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Squash([]Definition{d}, d.Name, 2, "both"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(d.Directory, "00001_one.sql")); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(d); err == nil || !strings.Contains(err.Error(), "replacement 00002_both.squash.json requires missing original migration missingsquash:1") {
		t.Fatal(err)
	}
}

func TestSquashAlreadySquashedHistory(t *testing.T) {
	d := Definition{Name: "resquash", Directory: t.TempDir()}
	for _, name := range []string{"one", "two"} {
		if _, err := RecordData(d, "SELECT 1;", "SELECT 1;", Options{Name: name}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Squash([]Definition{d}, d.Name, 2, "first"); err != nil {
		t.Fatal(err)
	}
	if _, err := RecordData(d, "SELECT 1;", "SELECT 1;", Options{Name: "third"}); err != nil {
		t.Fatal(err)
	}
	if _, err := Squash([]Definition{d}, d.Name, 3, "second"); err != nil {
		t.Fatal(err)
	}
	c, err := Load(d)
	if err != nil {
		t.Fatal(err)
	}
	steps, err := c.Plan(nil, nil)
	if err != nil || len(steps) != 1 || steps[0].Replacement == nil || len(steps[0].Replacement.Members) != 3 {
		t.Fatal(steps, err)
	}
}

func TestRetiredReplacementLifecycle(t *testing.T) {
	d := Definition{Name: "retire05", Directory: t.TempDir()}
	for _, name := range []string{"one", "two", "three"} {
		if _, err := RecordData(d, "SELECT 1;", "SELECT 1;", Options{Name: name}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Squash([]Definition{d}, d.Name, 2, "first"); err != nil {
		t.Fatal(err)
	}
	pool := runnerDB(t)
	cleanup := func() {
		pool.Exec("DELETE FROM cicadel_migration_checksums WHERE app='retire05'")
		pool.Exec("DELETE FROM cicadel_migration_replacements WHERE app='retire05'")
		pool.Exec("DROP TABLE IF EXISTS cicadel_retire05_versions")
	}
	cleanup()
	defer cleanup()
	ctx := context.Background()
	before, err := Load(d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Retire(ctx, pool, []Definition{{Name: d.Name, Source: os.DirFS(d.Directory)}}, d.Name, 2); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatal("read-only retirement", err)
	}
	if _, err := Retire(ctx, pool, []Definition{d}, d.Name, 2); err == nil || !strings.Contains(err.Error(), "has not crossed") {
		t.Fatal("unapplied retirement", err)
	}
	if err := (Runner{pool, before}).Apply(ctx, ApplyOptions{Targets: map[string]int64{d.Name: 2}}); err != nil {
		t.Fatal(err)
	}
	manifest, err := Retire(ctx, pool, []Definition{d}, d.Name, 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(manifest); err != nil {
		t.Fatal(err)
	}
	if _, err := Squash([]Definition{d}, d.Name, 3, "second"); err != nil {
		t.Fatal("squash after retirement", err)
	}
	retired, err := Load(d)
	if err != nil {
		t.Fatal(err)
	}
	if err := (Runner{pool, retired}).Apply(ctx, ApplyOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := retired.Plan(nil, nil); err != nil {
		t.Fatal("fresh plan", err)
	}
	if _, err := retired.Plan(nil, map[string]int64{d.Name: 0}); err == nil || !strings.Contains(err.Error(), "retired") {
		t.Fatal("rollback boundary", err)
	}
	if err := (Runner{pool, retired}).Apply(ctx, ApplyOptions{Targets: map[string]int64{d.Name: 2}, AllowDataLoss: true}); err != nil {
		t.Fatal("rollback to boundary", err)
	}
	cleanup()
	if err := (Runner{pool, before}).Apply(ctx, ApplyOptions{Targets: map[string]int64{d.Name: 1}}); err != nil {
		t.Fatal(err)
	}
	if _, err := (Runner{pool, retired}).Inspect(ctx, nil); err == nil || !strings.Contains(err.Error(), "partially applied retired history") {
		t.Fatal("partial deployment", err)
	}
	cleanup()
	if err := (Runner{pool, retired}).Apply(ctx, ApplyOptions{}); err != nil {
		t.Fatal("fresh retired install", err)
	}
	data, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifest, append(data, ' '), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(d); err == nil {
		t.Fatal("edited retirement accepted")
	}
}

func TestInconsistentOverlappingBranchesRejected(t *testing.T) {
	d := branchedHistory(t)
	if _, err := Squash([]Definition{d}, d.Name, 10, "left"); err != nil {
		t.Fatal(err)
	}
	if _, err := Squash([]Definition{d}, d.Name, 20, "right"); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(d); err == nil || !strings.Contains(err.Error(), "inconsistent overlapping replacements") {
		t.Fatal(err)
	}
}

func TestReplacementPreservesDependenciesAndRefusesNontransactional(t *testing.T) {
	a := Definition{Name: "squasha", Directory: t.TempDir()}
	b := Definition{Name: "squashb", Directory: t.TempDir()}
	if _, err := RecordData(a, "SELECT 1;", "SELECT 1;", Options{Name: "one"}); err != nil {
		t.Fatal(err)
	}
	if _, err := RecordData(b, "SELECT 1;", "SELECT 1;", Options{Name: "one", Dependencies: []Ref{{"squasha", 1}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := RecordData(a, "SELECT 1;", "SELECT 1;", Options{Name: "two", Dependencies: []Ref{{"squashb", 1}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := Squash([]Definition{a, b}, a.Name, 2, "with_dependencies"); err != nil {
		t.Fatal(err)
	}
	c, err := Load(a, b)
	if err != nil {
		t.Fatal(err)
	}
	steps, err := c.Plan(nil, nil)
	if err != nil || len(steps) != 3 || steps[0].Migration.Ref != (Ref{"squasha", 1}) || steps[1].Migration.Ref != (Ref{"squashb", 1}) || steps[2].Migration.Ref != (Ref{"squasha", 2}) {
		t.Fatal(steps, err)
	}
	for _, step := range steps {
		if step.Replacement != nil {
			t.Fatal("interleaved dependency bundled", steps)
		}
	}
	if _, err := RecordData(a, "SELECT 1;", "SELECT 1;", Options{Name: "outside_transaction", NonTransactionalData: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := Squash([]Definition{a, b}, a.Name, 3, "unsafe"); err == nil || !strings.Contains(err.Error(), "nontransactional migration") {
		t.Fatal(err)
	}
}

func TestIrreversibleReplacementCannotRollBack(t *testing.T) {
	d := Definition{Name: "squashirreversible", Directory: t.TempDir()}
	if _, err := RecordData(d, "SELECT 1;", "SELECT 1;", Options{Name: "one"}); err != nil {
		t.Fatal(err)
	}
	if _, err := RecordData(d, "SELECT 1;", "", Options{Name: "two"}); err != nil {
		t.Fatal(err)
	}
	if _, err := Squash([]Definition{d}, d.Name, 2, "irreversible"); err != nil {
		t.Fatal(err)
	}
	c, err := Load(d)
	if err != nil {
		t.Fatal(err)
	}
	steps, err := c.Plan(nil, nil)
	if err != nil || len(steps) != 1 || steps[0].Replacement == nil {
		t.Fatal(steps, err)
	}
	applied := map[Ref]string{}
	for _, m := range c.Ordered() {
		applied[m.Ref] = m.SHA256
	}
	if _, err := c.Plan(applied, map[string]int64{d.Name: 0}); err == nil || !strings.Contains(err.Error(), "irreversible migration") {
		t.Fatal(err)
	}
}

type squashSchemaV1 struct{ ID int64 }

func (squashSchemaV1) TableName() string { return "mig05_schema" }

type squashSchemaV2 struct {
	ID    int64
	Label string
}

func (squashSchemaV2) TableName() string { return "mig05_schema" }

func TestPostgresOptimizedReplacementSchema(t *testing.T) {
	pool := runnerDB(t)
	ctx := context.Background()
	cleanup := func() {
		pool.Exec("DROP TABLE IF EXISTS mig05_schema,cicadel_mig05opt_versions CASCADE")
		pool.Exec("DELETE FROM cicadel_migration_checksums WHERE app='mig05opt'")
		pool.Exec("DELETE FROM cicadel_migration_replacements WHERE app='mig05opt'")
	}
	cleanup()
	defer cleanup()
	d := Definition{Name: "mig05opt", Directory: t.TempDir(), Models: []any{squashSchemaV1{}}}
	if _, err := Generate(d, Options{}); err != nil {
		t.Fatal(err)
	}
	d.Models = []any{squashSchemaV2{}}
	if _, err := Generate(d, Options{}); err != nil {
		t.Fatal(err)
	}
	d.Models = []any{squashSchemaV1{}}
	if _, err := Generate(d, Options{Changes: []Change{{Kind: "drop_column", Table: "mig05_schema", Name: "label", Reason: "retire transient field"}}}); err != nil {
		t.Fatal(err)
	}
	original, err := Load(d)
	if err != nil {
		t.Fatal(err)
	}
	if err := (Runner{pool, original}).Apply(ctx, ApplyOptions{}); err != nil {
		t.Fatal(err)
	}
	columns := func() string {
		rows, err := pool.Query("SELECT column_name||':'||data_type||':'||is_nullable FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='mig05_schema' ORDER BY ordinal_position")
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var result []string
		for rows.Next() {
			var value string
			if err := rows.Scan(&value); err != nil {
				t.Fatal(err)
			}
			result = append(result, value)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return strings.Join(result, ",")
	}
	want := columns()
	cleanup()
	if _, err := Squash([]Definition{d}, d.Name, 3, "optimized"); err != nil {
		t.Fatal(err)
	}
	c, err := Load(d)
	if err != nil {
		t.Fatal(err)
	}
	steps, err := c.Plan(nil, nil)
	if err != nil || len(steps) != 1 || steps[0].Replacement == nil {
		t.Fatal(steps, err)
	}
	if strings.Contains(steps[0].Migration.Up, "ALTER TABLE") {
		t.Fatal("schema run was not folded", steps[0].Migration.Up)
	}
	if err := (Runner{pool, c}).Apply(ctx, ApplyOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := columns(); got != want {
		t.Fatalf("schema changed: original %s replacement %s", want, got)
	}
}

func TestPostgresReplacementFreshAndEveryOlderPrefix(t *testing.T) {
	pool := runnerDB(t)
	ctx := context.Background()
	cleanup := func() {
		pool.Exec("DROP TABLE IF EXISTS ym_change,cicadel_squashed_versions CASCADE")
		pool.Exec("DELETE FROM cicadel_migration_checksums WHERE app='squashed'")
		pool.Exec("DELETE FROM cicadel_migration_replacements WHERE app='squashed'")
	}
	cleanup()
	defer cleanup()
	d := Definition{Name: "squashed", Directory: t.TempDir(), Models: []any{changeV1{}}}
	if _, err := Generate(d, Options{}); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"first", "second"} {
		if _, err := RecordData(d, "INSERT INTO ym_change(code) VALUES('"+value+"');", "DELETE FROM ym_change WHERE code='"+value+"';", Options{}); err != nil {
			t.Fatal(err)
		}
	}
	path, err := Squash([]Definition{d}, d.Name, 3, "initial_history")
	if err != nil {
		t.Fatal(err)
	}
	c, err := Load(d)
	if err != nil {
		t.Fatal(err)
	}
	r := Runner{pool, c}
	steps, err := c.Plan(nil, nil)
	if err != nil || len(steps) != 1 || steps[0].Replacement == nil {
		t.Fatal(steps, err)
	}
	for _, prefix := range []int64{0, 1, 2, 3} {
		cleanup()
		if prefix > 0 {
			if err := r.Apply(ctx, ApplyOptions{Targets: map[string]int64{d.Name: prefix}}); err != nil {
				t.Fatal(prefix, err)
			}
		}
		if err := r.Apply(ctx, ApplyOptions{}); err != nil {
			t.Fatal(prefix, err)
		}
		var n int
		if err := pool.QueryRow("SELECT count(*) FROM ym_change").Scan(&n); err != nil || n != 2 {
			t.Fatal(prefix, n, err)
		}
		if err := r.Apply(ctx, ApplyOptions{Targets: map[string]int64{d.Name: 1}, AllowDataLoss: true}); err != nil {
			t.Fatal(err)
		}
		if err := r.Apply(ctx, ApplyOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	cleanup()
	if err := r.Apply(ctx, ApplyOptions{}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	missing, err := Load(d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (Runner{pool, missing}).Inspect(ctx, nil); err == nil || !strings.Contains(err.Error(), "replacement") {
		t.Fatal("missing executed replacement accepted", err)
	}
	if err := os.WriteFile(path, append(data, []byte(" ")...), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(d); err == nil {
		t.Fatal("edited replacement accepted")
	}
}

// TestReplacementPinsItsRendererVersion simulates a later renderer whose output
// differs: a committed format-2 bundle validates against the renderer version
// recorded in it, keeps loading, and a render failure is reported rather than
// silently changing the expected SQL.
func TestReplacementPinsItsRendererVersion(t *testing.T) {
	d := Definition{Name: "pinnedsquash", Directory: t.TempDir(), Models: []any{squashSchemaV1{}}}
	if _, err := Generate(d, Options{}); err != nil {
		t.Fatal(err)
	}
	d.Models = []any{squashSchemaV2{}}
	if _, err := Generate(d, Options{}); err != nil {
		t.Fatal(err)
	}
	path, err := Squash([]Definition{d}, d.Name, 2, "pinned")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var written Replacement
	if err := json.Unmarshal(data, &written); err != nil {
		t.Fatal(err)
	}
	if written.Format != 2 || written.RendererVersion != CurrentRendererVersion {
		t.Fatalf("bundle does not record its renderer: format %d renderer %d", written.Format, written.RendererVersion)
	}

	// A later release bumps the current renderer and changes its output.
	previousVersion, previousRender := replacementRendererVersion, renderReplacement
	t.Cleanup(func() { replacementRendererVersion, renderReplacement = previousVersion, previousRender })
	replacementRendererVersion = CurrentRendererVersion + 1
	renderReplacement = func(before, after State, version int) (SchemaSQL, error) {
		if version == CurrentRendererVersion+1 {
			sql, err := PostgreSQLRenderer{}.Render(before, after, RenderOptions{Version: CurrentRendererVersion})
			sql.Up = "-- renderer v" + fmt.Sprint(version) + "\n" + sql.Up
			return sql, err
		}
		return previousRender(before, after, version)
	}
	loaded, err := Load(d)
	if err != nil {
		t.Fatalf("committed bundle stopped loading after a renderer bump: %v", err)
	}
	if len(loaded.Replacements()) != 1 || loaded.Replacements()[0].Up != written.Up {
		t.Fatal("bundle SQL changed after a renderer bump")
	}

	// A render failure for the recorded version is a hard error.
	renderReplacement = func(State, State, int) (SchemaSQL, error) { return SchemaSQL{}, errors.New("renderer unavailable") }
	if _, err := Load(d); err == nil || !strings.Contains(err.Error(), "renderer unavailable") {
		t.Fatalf("render failure was not reported: %v", err)
	}
}

// TestRetireFailureLeavesHistoryUsable: a failure part-way through retirement
// (a file that cannot be removed, or failed validation) restores the source
// files and removes the manifest, so every migration command keeps working and
// retirement can simply be retried.
func TestRetireFailureLeavesHistoryUsable(t *testing.T) {
	d := Definition{Name: "retirefail", Directory: t.TempDir()}
	for _, name := range []string{"one", "two", "three"} {
		if _, err := RecordData(d, "SELECT 1;", "SELECT 1;", Options{Name: name}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Squash([]Definition{d}, d.Name, 2, "first"); err != nil {
		t.Fatal(err)
	}
	pool := runnerDB(t)
	cleanup := func() {
		pool.Exec("DELETE FROM cicadel_migration_checksums WHERE app='retirefail'")
		pool.Exec("DELETE FROM cicadel_migration_replacements WHERE app='retirefail'")
		pool.Exec("DROP TABLE IF EXISTS cicadel_retirefail_versions")
	}
	cleanup()
	defer cleanup()
	ctx := context.Background()
	before, err := Load(d)
	if err != nil {
		t.Fatal(err)
	}
	if err := (Runner{pool, before}).Apply(ctx, ApplyOptions{Targets: map[string]int64{d.Name: 2}}); err != nil {
		t.Fatal(err)
	}
	originals, err := filepath.Glob(filepath.Join(d.Directory, "0000[12]_*.sql"))
	if err != nil || len(originals) != 2 {
		t.Fatal(originals, err)
	}
	contents := map[string]string{}
	for _, path := range originals {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		contents[path] = string(data)
	}
	usable := func(when string) {
		t.Helper()
		if _, err := Load(d); err != nil {
			t.Fatalf("%s: history no longer loads: %v", when, err)
		}
		for path, want := range contents {
			if data, err := os.ReadFile(path); err != nil || string(data) != want {
				t.Fatalf("%s: %s not restored: %v", when, path, err)
			}
		}
		if manifests, _ := filepath.Glob(filepath.Join(d.Directory, "*.retire.json")); len(manifests) != 0 {
			t.Fatalf("%s: partial manifest left behind: %v", when, manifests)
		}
		if leftovers, _ := filepath.Glob(filepath.Join(d.Directory, ".retire-*")); len(leftovers) != 0 {
			t.Fatalf("%s: temporary file left behind: %v", when, leftovers)
		}
	}
	previousRemove, previousValidate := removeRetiredFile, validateRetirement
	t.Cleanup(func() { removeRetiredFile, validateRetirement = previousRemove, previousValidate })

	calls := 0
	removeRetiredFile = func(path string) error {
		if calls++; calls == 2 {
			return errors.New("file locked")
		}
		return previousRemove(path)
	}
	if _, err := Retire(ctx, pool, []Definition{d}, d.Name, 2); err == nil || !strings.Contains(err.Error(), "file locked") {
		t.Fatalf("removal failure = %v", err)
	}
	usable("after a removal failure")

	removeRetiredFile = previousRemove
	validateRetirement = func([]Definition) error { return errors.New("validation failed") }
	if _, err := Retire(ctx, pool, []Definition{d}, d.Name, 2); err == nil || !strings.Contains(err.Error(), "validation failed") {
		t.Fatalf("validation failure = %v", err)
	}
	usable("after a validation failure")

	validateRetirement = previousValidate
	if _, err := Retire(ctx, pool, []Definition{d}, d.Name, 2); err != nil {
		t.Fatalf("retry after failures: %v", err)
	}
	if _, err := Load(d); err != nil {
		t.Fatal(err)
	}
}

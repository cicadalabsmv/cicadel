package migrations

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// The curriculum app is the dependency; the profile app depends on it. A flag in
// curriculum also points back at a profile through a table-only stub, which in a
// real project avoids a Go import cycle between the two model packages.
type dx27Curriculum struct {
	ID    int64
	Title string
}

func (dx27Curriculum) TableName() string { return "dx27_curricula" }

type dx27Profile struct {
	ID           int64
	CurriculumID *int64
	Curriculum   *dx27Curriculum `gorm:"constraint:OnDelete:SET NULL"`
}

func (dx27Profile) TableName() string { return "dx27_profiles" }

type dx27ProfileRef struct{ ID int64 }

func (dx27ProfileRef) TableName() string { return "dx27_profiles" }

type dx27Flag struct {
	ID           int64
	CurriculumID int64
	Curriculum   dx27Curriculum `gorm:"constraint:OnDelete:CASCADE"`
	ProfileID    int64
	Profile      dx27ProfileRef `gorm:"constraint:OnDelete:CASCADE"`
}

func (dx27Flag) TableName() string { return "dx27_flags" }

func dx27Apps(t *testing.T) (curriculum, profile Definition) {
	t.Helper()
	root := t.TempDir()
	curriculum = Definition{Name: "dx27curriculum", Directory: filepath.Join(root, "curriculum"), Models: []any{dx27Curriculum{}, dx27Flag{}}}
	profile = Definition{Name: "dx27profile", Directory: filepath.Join(root, "profile"), Models: []any{dx27Profile{}}}
	curriculum.References = []ReferenceSource{{App: profile.Name, Version: 1, Directory: profile.Directory, Deferred: true}}
	profile.References = []ReferenceSource{{App: curriculum.Name, Version: 1, Directory: curriculum.Directory}}
	return curriculum, profile
}

func generateCycle(t *testing.T) (curriculum, profile Definition) {
	t.Helper()
	curriculum, profile = dx27Apps(t)
	first, err := Generate(curriculum, Options{Name: "initial"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"dx27_flags.fk_dx27_flags_profile"}; !reflect.DeepEqual(first.DeferredForeignKeys, want) {
		t.Fatalf("deferred = %v", first.DeferredForeignKeys)
	}
	if strings.Contains(first.SQL, "fk_dx27_flags_profile") || !strings.Contains(first.SQL, "fk_dx27_flags_curriculum") {
		t.Fatalf("initial curriculum SQL:\n%s", first.SQL)
	}
	again, err := Generate(curriculum, Options{Check: true})
	if err != nil || again.Changed || len(again.DeferredForeignKeys) != 1 {
		t.Fatalf("pending deferred reference must not report changes: %+v %v", again, err)
	}
	if _, err := Generate(profile, Options{Name: "initial"}); err != nil {
		t.Fatal(err)
	}
	if _, err := Generate(curriculum, Options{Check: true}); !errors.Is(err, ErrChanges) {
		t.Fatalf("recorded deferred reference must require a migration: %v", err)
	}
	second, err := Generate(curriculum, Options{Name: "profile_flags"})
	if err != nil {
		t.Fatal(err)
	}
	if second.Version != 2 || len(second.DeferredForeignKeys) != 0 || !strings.Contains(second.SQL, `ADD CONSTRAINT "fk_dx27_flags_profile" FOREIGN KEY ("profile_id") REFERENCES "dx27_profiles" ("id")`) || strings.Contains(second.SQL, "CREATE TABLE") {
		t.Fatalf("later curriculum migration:\n%s", second.SQL)
	}
	return curriculum, profile
}

func TestDeferredReferenceSplitsCrossAppCycle(t *testing.T) {
	curriculum, profile := generateCycle(t)
	want := []Ref{{curriculum.Name, 1}, {profile.Name, 1}, {curriculum.Name, 2}}
	for _, defs := range [][]Definition{{curriculum, profile}, {profile, curriculum}} {
		c, err := Load(defs...)
		if err != nil {
			t.Fatal(err)
		}
		var got []Ref
		for _, m := range c.Ordered() {
			got = append(got, m.Ref)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("order = %v", got)
		}
		if !reflect.DeepEqual(c.Ordered()[2].Dependencies, []Ref{{profile.Name, 1}, {curriculum.Name, 1}}) {
			t.Fatalf("dependencies = %v", c.Ordered()[2].Dependencies)
		}
	}
	// History is unchanged by the declaration: a strict reference still fails
	// while its pinned version is missing.
	strict, _ := dx27Apps(t)
	strict.References[0].Deferred = false
	if _, err := Generate(strict, Options{DryRun: true}); err == nil {
		t.Fatal("strict missing reference accepted")
	}
}

func TestMigrationCycleRejected(t *testing.T) {
	root := t.TempDir()
	a := Definition{Name: "dx27a", Directory: filepath.Join(root, "a"), Models: []any{dx27Curriculum{}}}
	b := Definition{Name: "dx27b", Directory: filepath.Join(root, "b"), Models: []any{dx27ProfileRef{}}}
	if _, err := Generate(a, Options{Dependencies: []Ref{{b.Name, 1}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := Generate(b, Options{Dependencies: []Ref{{a.Name, 1}}}); err != nil {
		t.Fatal(err)
	}
	_, err := Load(a, b)
	if err == nil || !strings.Contains(err.Error(), "migration dependency cycle dx27a:1 -> dx27b:1 -> dx27a:1") {
		t.Fatalf("cycle error = %v", err)
	}
}

func TestMissingOrRenamedDependencyRejected(t *testing.T) {
	root := t.TempDir()
	a := Definition{Name: "mig03a", Directory: filepath.Join(root, "a"), Models: []any{dx27Curriculum{}}}
	b := Definition{Name: "mig03b", Directory: filepath.Join(root, "b"), Models: []any{dx27ProfileRef{}}}
	if _, err := Generate(a, Options{}); err != nil {
		t.Fatal(err)
	}
	if _, err := Generate(b, Options{Dependencies: []Ref{{App: a.Name, Version: 1}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(b); err == nil || !strings.Contains(err.Error(), "missing migration dependency mig03a:1") {
		t.Fatal(err)
	}
	renamedApp := a
	renamedApp.Name = "mig03renamed"
	if _, err := Load(renamedApp, b); err == nil || !strings.Contains(err.Error(), "incompatible migration") {
		t.Fatal(err)
	}
	files, err := os.ReadDir(a.Directory)
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if strings.HasSuffix(file.Name(), ".sql") {
			if err := os.Rename(filepath.Join(a.Directory, file.Name()), filepath.Join(a.Directory, "00002_initial.sql")); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := Load(a, b); err == nil || !strings.Contains(err.Error(), "incompatible migration") {
		t.Fatal(err)
	}
}

func TestPostgresDeferredReferenceCycle(t *testing.T) {
	pool := runnerDB(t)
	ctx := context.Background()
	cleanup := func() {
		pool.Exec("DROP TABLE IF EXISTS dx27_flags,dx27_profiles,dx27_curricula,cicadel_dx27curriculum_versions,cicadel_dx27profile_versions CASCADE")
		pool.Exec("DELETE FROM cicadel_migration_checksums WHERE app IN ('dx27curriculum','dx27profile')")
	}
	cleanup()
	defer cleanup()
	curriculum, profile := generateCycle(t)
	c, err := Load(profile, curriculum)
	if err != nil {
		t.Fatal(err)
	}
	r := Runner{pool, c}
	if err := r.Apply(ctx, ApplyOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := r.Verify(ctx); err != nil {
		t.Fatal(err)
	}
	var constraints []string
	rows, err := pool.Query("SELECT conname FROM pg_constraint WHERE contype='f' AND conrelid::regclass::text IN ('dx27_flags','dx27_profiles') ORDER BY conname")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		constraints = append(constraints, name)
	}
	rows.Close()
	if want := []string{"fk_dx27_flags_curriculum", "fk_dx27_flags_profile", "fk_dx27_profiles_curriculum"}; !reflect.DeepEqual(constraints, want) {
		t.Fatalf("foreign keys = %v", constraints)
	}
	for _, stmt := range []string{
		"INSERT INTO dx27_curricula(id,title) VALUES(1,'Go')",
		"INSERT INTO dx27_profiles(id,curriculum_id) VALUES(1,1)",
		"INSERT INTO dx27_flags(curriculum_id,profile_id) VALUES(1,1)",
	} {
		if _, err := pool.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec("INSERT INTO dx27_flags(curriculum_id,profile_id) VALUES(1,999)"); err == nil {
		t.Fatal("missing deferred cross-app foreign key")
	}
	// The dependency cannot be rolled back below the dependent's migration.
	if err := r.Apply(ctx, ApplyOptions{Targets: map[string]int64{profile.Name: 0}, AllowDataLoss: true}); err == nil {
		t.Fatal("rolled back a profile migration that curriculum:2 requires")
	}
	steps, err := c.Plan(map[Ref]string{{curriculum.Name, 1}: c.migrations[Ref{curriculum.Name, 1}].SHA256, {profile.Name, 1}: c.migrations[Ref{profile.Name, 1}].SHA256, {curriculum.Name, 2}: c.migrations[Ref{curriculum.Name, 2}].SHA256}, map[string]int64{curriculum.Name: 0, profile.Name: 0})
	if err != nil {
		t.Fatal(err)
	}
	var down []Ref
	for _, step := range steps {
		if !step.Down {
			t.Fatal("unexpected forward step")
		}
		down = append(down, step.Migration.Ref)
	}
	if want := []Ref{{curriculum.Name, 2}, {profile.Name, 1}, {curriculum.Name, 1}}; !reflect.DeepEqual(down, want) {
		t.Fatalf("rollback order = %v", down)
	}
	if err := r.Apply(ctx, ApplyOptions{Targets: map[string]int64{curriculum.Name: 0, profile.Name: 0}, AllowDataLoss: true}); err != nil {
		t.Fatal(err)
	}
	var remaining int
	if err := pool.QueryRow("SELECT count(*) FROM pg_tables WHERE tablename IN ('dx27_flags','dx27_profiles','dx27_curricula')").Scan(&remaining); err != nil || remaining != 0 {
		t.Fatal(remaining, err)
	}
	if err := r.Apply(ctx, ApplyOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := r.Verify(ctx); err != nil {
		t.Fatal(err)
	}
}

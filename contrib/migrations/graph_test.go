package migrations

import (
	"context"
	"os"
	"strings"
	"testing"
)

func branchedHistory(t *testing.T) Definition {
	t.Helper()
	d := Definition{Name: "branches", Directory: t.TempDir()}
	initial, err := Snapshot([]any{changeV1{}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Record(d, initial, Options{}); err != nil {
		t.Fatal(err)
	}
	left := cloneState(initial)
	left.Tables[0].Columns = append(left.Tables[0].Columns, Column{Name: "left_value", Type: "text"})
	if _, err := Record(d, left, Options{Parents: []int64{1}, Version: 10}); err != nil {
		t.Fatal(err)
	}
	right := cloneState(initial)
	right.Tables[0].Columns = append(right.Tables[0].Columns, Column{Name: "right_value", Type: "text"})
	if _, err := Record(d, right, Options{Parents: []int64{1}, Version: 20}); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(d); err == nil || !strings.Contains(err.Error(), "branch conflict") {
		t.Fatal("unmerged branch accepted", err)
	}
	both := cloneState(left)
	both.Tables[0].Columns = append(both.Tables[0].Columns, Column{Name: "right_value", Type: "text"})
	if _, err := Record(d, both, Options{}); err == nil {
		t.Fatal("implicit merge accepted")
	}
	if _, err := Record(d, both, Options{Parents: []int64{1, 10}, Merge: true}); err == nil || !strings.Contains(err.Error(), "all current branch heads") {
		t.Fatal("non-head merge accepted", err)
	}
	withNewChange := cloneState(both)
	withNewChange.Tables[0].Columns = append(withNewChange.Tables[0].Columns, Column{Name: "unrelated", Type: "text"})
	if _, err := Record(d, withNewChange, Options{Merge: true}); err == nil || !strings.Contains(err.Error(), "record model changes in a later migration") {
		t.Fatal("merge mixed with model edit", err)
	}
	merged, err := Record(d, both, Options{Parents: []int64{10, 20}, Merge: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(merged.SQL, "SELECT 1;") {
		t.Fatal(merged.SQL)
	}
	return d
}
func TestBranchConflictAndExplicitMerge(t *testing.T) {
	d := branchedHistory(t)
	c, err := Load(d)
	if err != nil {
		t.Fatal(err)
	}
	steps, err := c.Plan(nil, nil)
	if err != nil || len(steps) != 4 {
		t.Fatal(steps, err)
	}
	steps, err = c.Plan(nil, map[string]int64{"branches": 10})
	if err != nil || len(steps) != 2 || steps[1].Migration.Ref.Version != 10 {
		t.Fatal(steps, err)
	}
	// Conflicting independent edits cannot be papered over by a merge marker.
	g, err := readGraph(d)
	if err != nil {
		t.Fatal(err)
	}
	initial := g.Nodes[1].Artifact.Schema
	a := cloneState(initial)
	a.Tables[0].Columns = append(a.Tables[0].Columns, Column{Name: "collision", Type: "text"})
	merged, err := applySchemaDelta(initial, initial, a)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := applySchemaDelta(merged, initial, a); err == nil {
		t.Fatal("duplicate branch operation accepted")
	}
	// Existing artifacts cannot silently lose a parent.
	if err := os.Remove(g.Nodes[10].Path); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(d); err == nil {
		t.Fatal("missing branch parent accepted")
	}
}
func TestPostgresMergedFreshAndPartiallyAppliedBranches(t *testing.T) {
	pool := runnerDB(t)
	ctx := context.Background()
	d := branchedHistory(t)
	c, err := Load(d)
	if err != nil {
		t.Fatal(err)
	}
	r := Runner{pool, c}
	cleanup := func() {
		pool.Exec("DROP TABLE IF EXISTS ym_change,cicadel_branches_versions CASCADE")
		pool.Exec("DELETE FROM cicadel_migration_checksums WHERE app='branches'")
	}
	cleanup()
	defer cleanup()
	for _, target := range []int64{0, 1, 10, 20} {
		cleanup()
		if target > 0 {
			if err := r.Apply(ctx, ApplyOptions{Targets: map[string]int64{"branches": target}}); err != nil {
				t.Fatal(target, err)
			}
			if _, err := pool.Exec("INSERT INTO ym_change(code) VALUES('preserved')"); err != nil {
				t.Fatal(err)
			}
		}
		if err := r.Apply(ctx, ApplyOptions{}); err != nil {
			t.Fatal(target, err)
		}
		if err := r.Verify(ctx); err != nil {
			t.Fatal(err)
		}
		if target > 0 {
			var value string
			if err := pool.QueryRow("SELECT code FROM ym_change").Scan(&value); err != nil || value != "preserved" {
				t.Fatal(value, err)
			}
		}
		if err := r.Apply(ctx, ApplyOptions{Targets: map[string]int64{"branches": 10}, AllowDataLoss: true}); err != nil {
			t.Fatal(err)
		}
		if err := r.Verify(ctx); err != nil {
			t.Fatal(err)
		}
		if err := r.Apply(ctx, ApplyOptions{}); err != nil {
			t.Fatal(err)
		}
	}
}

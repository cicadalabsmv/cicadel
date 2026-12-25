package formsets

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/forms/model"
	"gorm.io/gorm"
)

func relatedFixture(t testing.TB, distinct int, scope model.Scope) (*Set[item], url.Values, *statementLog) {
	t.Helper()
	db := testDB(t, true)
	if err := db.Exec(`INSERT INTO formset_parents SELECT i,10 FROM generate_series(3,102) i;
 INSERT INTO formset_items(parent_id,title,count)
 SELECT 1, 'original-' || i, 1 FROM generate_series(4,101) i`).Error; err != nil {
		t.Fatal(err)
	}
	log := &statementLog{Interface: db.Logger}
	c := config()
	c.MaxForms, c.MaxItems = 100, 100
	c.Model.Fields[1].Check = model.Related[parent]("count", scope)
	set := mustSet(t, db.Session(&gorm.Session{Logger: log}), c)
	var rows []url.Values
	for i := range 100 {
		id := i + 1
		if id >= 3 {
			id++
		}
		rows = append(rows, url.Values{"id": {strconv.Itoa(id)}, "title": {"row-" + strconv.Itoa(i)}, "count": {strconv.Itoa(3 + i%distinct)}})
	}
	return set, input(rows...), log
}

func (l *statementLog) shares() int {
	n := 0
	for _, sql := range l.sql {
		if strings.Contains(sql, "FOR SHARE") {
			n++
		}
	}
	return n
}

func BenchmarkRelatedSave(b *testing.B) {
	for _, distinct := range []int{3, 100} {
		b.Run(strconv.Itoa(distinct), func(b *testing.B) {
			set, values, log := relatedFixture(b, distinct, func(db *gorm.DB) *gorm.DB { return db.Where("owner_id = ?", 10) })
			var shares int
			for b.Loop() {
				log.sql = log.sql[:0]
				if _, err := set.Bind(values).Save(b.Context(), collection(1)); err != nil {
					b.Fatal(err)
				}
				shares += log.shares()
			}
			b.ReportMetric(float64(shares)/float64(b.N), "shares/op")
		})
	}
}

func TestRelatedLocksPerSave(t *testing.T) {
	calls := 0
	set, values, log := relatedFixture(t, 3, func(db *gorm.DB) *gorm.DB {
		calls++
		return db.Where("owner_id = ?", 10)
	})
	bound := set.Bind(values)
	for range 2 {
		calls = 0
		log.sql = nil
		result, err := bound.Save(t.Context(), collection(1))
		if err != nil {
			t.Fatal(err)
		}
		if calls != 100 || len(result.Saved) != 100 || log.shares() != 3 {
			t.Fatalf("scope calls=%d saved=%d locks=%d", calls, len(result.Saved), log.shares())
		}
	}
	// A new transaction must recheck a choice that has since become unavailable.
	if err := set.db.Exec("UPDATE formset_parents SET owner_id=20 WHERE id=4").Error; err != nil {
		t.Fatal(err)
	}
	_, err := bound.Save(t.Context(), collection(1))
	assertRelatedError(t, err, 1)
}

func assertRelatedError(t *testing.T, err error, row int) {
	t.Helper()
	var invalid *Errors
	if !errors.As(err, &invalid) || invalid.Rows[row]["count"] != "Select an available related record." {
		t.Fatalf("want related error at row %d, got %#v", row, err)
	}
}

func TestRelatedRechecksScope(t *testing.T) {
	for _, mode := range []string{"tenant", "deferred", "offset", "subquery"} {
		t.Run(mode, func(t *testing.T) {
			calls := 0
			set, values, log := relatedFixture(t, 1, func(db *gorm.DB) *gorm.DB {
				calls++
				if mode == "subquery" {
					// The preceding formset write changes the answer for this scope.
					return db.Where("NOT EXISTS (SELECT 1 FROM formset_items WHERE title = ?)", "row-0")
				}
				if calls == 1 {
					return db.Where("owner_id = ?", 10)
				}
				switch mode {
				case "offset":
					return db.Where("owner_id = ?", 10).Offset(1)
				case "deferred":
					return db.Scopes(func(db *gorm.DB) *gorm.DB { return db.Where("owner_id = ?", 20) })
				default:
					return db.Where("owner_id = ?", 20)
				}
			})
			_, err := set.Bind(values).Save(t.Context(), collection(1))
			assertRelatedError(t, err, 1)
			if log.shares() != 2 {
				t.Fatalf("got %d locks", log.shares())
			}
			var row item
			if err := set.db.First(&row, 1).Error; err != nil || row.Title != "one" {
				t.Fatalf("partial write: %+v %v", row, err)
			}
		})
	}
}

func TestRelatedHookCanChangeLockedRow(t *testing.T) {
	set, values, _ := relatedFixture(t, 1, func(db *gorm.DB) *gorm.DB { return db.Where("owner_id = ?", 10) })
	c := set.config
	c.Model.AfterSave = func(_ context.Context, tx *gorm.DB, _ *item) error {
		return tx.Exec("UPDATE formset_parents SET owner_id=20 WHERE id=3").Error
	}
	_, err := mustSet(t, set.db, c).Bind(values).Save(t.Context(), collection(1))
	assertRelatedError(t, err, 1)
}

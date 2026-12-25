package querygen_test

import (
	"database/sql/driver"
	"os"
	"path/filepath"
	"strings"
	"testing"

	querygen "github.com/cicadalabsmv/cicadel/contrib/querygen"
)

// storageValue mirrors the core fields types (fields.Decimal, fields.UUID,
// fields.JSON, fields.Int64Array): a Scanner/Valuer reporting its PostgreSQL
// storage type through GormDataType. The end-to-end compile and PostgreSQL run
// with the real types lives in contrib/migrations TestFieldsConsumer.
type storageValue string

func (storageValue) GormDataType() string           { return "numeric" }
func (v storageValue) Value() (driver.Value, error) { return string(v), nil }
func (v *storageValue) Scan(src any) error          { *v = storageValue(src.(string)); return nil }

type Ledger struct {
	ID      int64        `gorm:"primaryKey"`
	Total   storageValue `gorm:"type:numeric(12,2)"`
	Refund  *storageValue
	Payload storageValue `gorm:"type:jsonb"`
}

func TestStorageFieldQueries(t *testing.T) {
	out := filepath.Join(t.TempDir(), "query")
	if err := querygen.Generate(querygen.Config{Models: []any{Ledger{}}, OutputDirectory: out}); err != nil {
		t.Fatal(err)
	}
	source, err := os.ReadFile(filepath.Join(out, "ledgers.gen.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Total   field.Field", "Refund  field.Field", "Payload field.Field", `field.NewField(tableName, "total")`} {
		if !strings.Contains(string(source), want) {
			t.Errorf("generated query lacks %q:\n%s", want, source)
		}
	}
}

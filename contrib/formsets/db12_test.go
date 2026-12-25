package formsets

import (
	"strings"
	"testing"

	model "github.com/cicadalabsmv/cicadel/pkg/forms/model"
)

type db12SetRow struct {
	Tenant int64  `gorm:"primaryKey;autoIncrement:false"`
	Code   string `gorm:"primaryKey"`
	Title  string
}

func TestCompositeFormsetDiagnostic(t *testing.T) {
	db := testDB(t, false)
	_, err := New[db12SetRow](db, Config[db12SetRow]{Model: model.Config[db12SetRow]{Fields: []model.Field{{Name: "Title"}}}})
	if err == nil || !strings.Contains(err.Error(), "composite primary keys are unsupported") {
		t.Fatalf("diagnostic: %v", err)
	}
}

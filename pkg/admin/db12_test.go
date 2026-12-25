package admin

import (
	"context"
	"net/http"
	"strings"
	"testing"

	model "github.com/cicadalabsmv/cicadel/pkg/forms/model"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

type db12AdminRow struct {
	Tenant int64  `gorm:"primaryKey;autoIncrement:false"`
	Code   string `gorm:"primaryKey"`
	Title  string
}

func TestCompositeAdminDiagnostic(t *testing.T) {
	db, err := gorm.Open(postgres.Open("host=localhost user=unused dbname=unused"), &gorm.Config{DisableAutomaticPing: true})
	if err != nil {
		t.Fatal(err)
	}
	_, err = Routes(Config[db12AdminRow]{DB: db, Slug: "composite", Fields: []Field{{Name: "Title"}}, Authorize: func(*http.Request, Action, *db12AdminRow) bool { return true }, Scope: func(_ *http.Request, q *gorm.DB) *gorm.DB { return q }, CSRFToken: func(context.Context) string { return "" }, Model: model.Config[db12AdminRow]{Fields: []model.Field{{Name: "Title"}}}})
	if err == nil || !strings.Contains(err.Error(), "composite primary keys are unsupported") {
		t.Fatalf("diagnostic: %v", err)
	}
}

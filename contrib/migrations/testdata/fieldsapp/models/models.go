// Package models is a consumer application's model package using the core
// fields types with no migrations.CustomType registration.
package models

import (
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/fields"
)

type Details struct {
	Customer string   `json:"customer"`
	Lines    []string `json:"lines"`
}

type Invoice struct {
	ID        fields.UUID          `gorm:"primaryKey"`
	Total     fields.Decimal       `gorm:"type:numeric(12,2);not null;default:0"`
	Discount  *fields.Decimal      `gorm:"type:numeric(5,2)"`
	Details   fields.JSON[Details] `gorm:"not null"`
	LineIDs   fields.Int64Array    `gorm:"not null;default:'{}'"`
	Tags      fields.TextArray     `gorm:"not null"`
	Parent    *fields.UUID
	Extra     *fields.JSON[map[string]int]
	Code      SKU `gorm:"not null"`
	CreatedAt time.Time
}

func (Invoice) TableName() string { return "fieldsapp_invoices" }

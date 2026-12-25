// Package fields provides typed model fields for PostgreSQL storage types that
// have no direct Go equivalent: exact decimals for numeric(p,s) money columns,
// typed jsonb documents, UUIDs and bigint[]/text[] arrays.
//
// Each type implements sql.Scanner and driver.Valuer, works with GORM over the
// pgx stdlib driver and declares its PostgreSQL storage type through
// GormDataType. Model migrations recognise these storage types directly, so a
// project uses them without registering migrations.CustomType entries:
//
//	type Invoice struct {
//		ID      fields.UUID                `gorm:"primaryKey"`
//		Total   fields.Decimal             `gorm:"type:numeric(12,2);not null"`
//		Details fields.JSON[InvoiceDetail] `gorm:"not null"`
//		LineIDs fields.Int64Array          `gorm:"not null"`
//		Tags    fields.TextArray
//	}
//
// Decimal reports the bare "numeric" type; give money columns an explicit
// precision and scale with type:numeric(p,s). Use a pointer field such as
// *fields.Decimal for a nullable column; the value types reject SQL NULL rather
// than inventing a zero value, except JSON and the arrays, which scan NULL as
// their zero value.
package fields

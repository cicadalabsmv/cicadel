package models

type AuditFields struct {
	Code string `gorm:"column:reference_code"`
}

// CompositeDocument verifies composite keys and promoted, overridden columns in generated queries.
type CompositeDocument struct {
	Tenant      int64  `gorm:"primaryKey;autoIncrement:false"`
	Number      string `gorm:"primaryKey"`
	AuditFields `gorm:"embedded;embeddedPrefix:audit_"`
	Title       string
}

func (CompositeDocument) TableName() string { return "db12_query_documents" }

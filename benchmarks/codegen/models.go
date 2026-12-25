// Package codegenbench implements the reproducible 3-app benchmark suite
// comparing manual Cicadel v0.6.0 handlers/templates against
// views.Resource[T], ui/kit, and pkg/codegen code generation on PostgreSQL.
package codegenbench

import "time"

// BlogCategory groups editorial posts in Benchmark B1.
type BlogCategory struct {
	ID        int64     `gorm:"primaryKey"`
	Name      string    `gorm:"size:120;not null"`
	Slug      string    `gorm:"size:120;not null;uniqueIndex"`
	Version   int64     `gorm:"not null;default:1"`
	CreatedAt time.Time `gorm:"autoCreateTime"`
}

func (BlogCategory) TableName() string { return "bench_blog_categories" }

// BlogPost is the primary editorial resource in Benchmark B1.
type BlogPost struct {
	ID         int64     `gorm:"primaryKey"`
	CategoryID *int64    `gorm:""`
	AuthorID   int64     `gorm:"not null"`
	Title      string    `gorm:"size:200;not null"`
	Slug       string    `gorm:"size:200;not null"`
	Body       string    `gorm:"not null"`
	Published  bool      `gorm:"not null;default:false"`
	Version    int64     `gorm:"not null;default:1"`
	CreatedAt  time.Time `gorm:"autoCreateTime"`
}

func (BlogPost) TableName() string { return "bench_blog_posts" }

// SaasWorkspace represents a tenant workspace in Benchmark B2.
type SaasWorkspace struct {
	ID        int64     `gorm:"primaryKey"`
	Name      string    `gorm:"size:120;not null"`
	Slug      string    `gorm:"size:120;not null;uniqueIndex"`
	Version   int64     `gorm:"not null;default:1"`
	CreatedAt time.Time `gorm:"autoCreateTime"`
}

func (SaasWorkspace) TableName() string { return "bench_saas_workspaces" }

// SaasProject is a tenant-scoped project in Benchmark B2.
type SaasProject struct {
	ID        int64     `gorm:"primaryKey"`
	TenantID  int64     `gorm:"not null;index"`
	OwnerID   int64     `gorm:"not null"`
	Name      string    `gorm:"size:160;not null"`
	Code      string    `gorm:"size:40;not null"`
	Version   int64     `gorm:"not null;default:1"`
	CreatedAt time.Time `gorm:"autoCreateTime"`
}

func (SaasProject) TableName() string { return "bench_saas_projects" }

// SaasTask is a tenant-scoped task with optimistic locking and custom actions in Benchmark B2.
type SaasTask struct {
	ID        int64     `gorm:"primaryKey"`
	TenantID  int64     `gorm:"not null;index"`
	OwnerID   int64     `gorm:"not null"`
	ProjectID int64     `gorm:"not null;index"`
	Title     string    `gorm:"size:200;not null"`
	Status    string    `gorm:"size:32;not null;default:'open'"`
	Priority  string    `gorm:"size:32;not null;default:'normal'"`
	Notes     string    `gorm:"not null;default:''"`
	Version   int64     `gorm:"not null;default:1"`
	CreatedAt time.Time `gorm:"autoCreateTime"`
}

func (SaasTask) TableName() string { return "bench_saas_tasks" }

// Product is the catalog resource exercised in Benchmark B3.
type Product struct {
	ID          int64     `gorm:"primaryKey"`
	Name        string    `gorm:"size:200;not null"`
	SKU         string    `gorm:"size:64;not null"`
	PriceCents  int64     `gorm:"not null"`
	Description string    `gorm:"type:text"`
	Published   bool      `gorm:"not null;default:false"`
	Version     int64     `gorm:"not null;default:1"`
	CreatedAt   time.Time `gorm:"autoCreateTime"`
	UpdatedAt   time.Time `gorm:"autoUpdateTime"`
}

func (Product) TableName() string { return "bench_catalog_products" }

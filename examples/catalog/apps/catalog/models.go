package catalog

type Category struct {
	ID   int64
	Name string
}

func (Category) TableName() string { return "catalog_categories" }

type Product struct {
	ID         int64
	Name       string
	PriceCents int64
	CategoryID int64
	Category   Category
}

func (Product) TableName() string { return "catalog_products" }

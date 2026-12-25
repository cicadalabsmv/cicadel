// Command generate writes the consumer's recorded migration and typed queries.
package main

import (
	"log"
	"os"

	"example.com/fieldsapp/models"
	"github.com/cicadalabsmv/cicadel/contrib/migrations"
	"github.com/cicadalabsmv/cicadel/contrib/querygen"
)

func main() {
	// The custom SKU needs explicit versioned storage metadata; built-in fields
	// still map implicitly.
	result, err := migrations.Generate(migrations.Definition{Name: "fieldsapp", Directory: "migrations", Models: []any{models.Invoice{}}, CustomTypes: map[string]migrations.CustomType{"sku": {Name: "sku", Version: 1, SQL: "text"}}}, migrations.Options{})
	if err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile("generated.sql", []byte(result.SQL), 0o644); err != nil {
		log.Fatal(err)
	}
	if err := querygen.Generate(querygen.Config{Models: []any{models.Invoice{}}, OutputDirectory: "query"}); err != nil {
		log.Fatal(err)
	}
}

package main

import (
	querygen "github.com/cicadalabsmv/cicadel/contrib/querygen"
	"github.com/cicadalabsmv/cicadel/contrib/querygen/example/models"
	"log"
)

func main() {
	if err := querygen.Generate(querygen.Config{Models: []any{models.Note{}}, OutputDirectory: "example/query"}); err != nil {
		log.Fatal(err)
	}
}

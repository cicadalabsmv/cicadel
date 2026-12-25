package formsets

import (
	"context"
	"fmt"
	"reflect"
	"sync"

	model "github.com/cicadalabsmv/cicadel/pkg/forms/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/schema"
)

// Inline binds child T rows to an authorized parent P using a Go foreign-key
// field name. parentID is trusted route/application input. The parent lock
// serializes collection membership and limits, including concurrent additions.
func Inline[P, T any](parentID any, foreignKey string, authorize model.Scope) Collection[T] {
	return inlineCollection[P, T](parentID, foreignKey, authorize, "", nil)
}

func inlineCollection[P, T any](parentID any, foreignKey string, authorize model.Scope, parentPK string, childFK *schema.Field) Collection[T] {
	parentIsStruct := reflect.TypeFor[P]().Kind() == reflect.Struct
	var (
		parentOnce sync.Once
		parentErr  error

		childOnce sync.Once
		childErr  error
	)
	resolveChildFK := func(tx *gorm.DB) (*schema.Field, error) {
		childOnce.Do(func() {
			if childFK != nil && childFK.DBName != "" {
				return
			}
			stmt := &gorm.Statement{DB: tx}
			if err := stmt.Parse(new(T)); err != nil {
				childErr = err
				return
			}
			sf := stmt.Schema.FieldsByName[foreignKey]
			if sf == nil || sf.DBName == "" {
				childErr = fmt.Errorf("invalid inline foreign key %q", foreignKey)
				return
			}
			childFK = sf
		})
		return childFK, childErr
	}
	return Collection[T]{Protected: []string{foreignKey}, Lock: func(ctx context.Context, tx *gorm.DB) error {
		if parentID == nil || authorize == nil || !parentIsStruct {
			return fmt.Errorf("inline requires a parent identity, struct and authorization scope")
		}
		parentOnce.Do(func() {
			if parentPK != "" {
				return
			}
			stmt := &gorm.Statement{DB: tx}
			if err := stmt.Parse(new(P)); err != nil {
				parentErr = err
				return
			}
			if len(stmt.Schema.PrimaryFields) != 1 {
				parentErr = fmt.Errorf("inline parent requires one primary key")
				return
			}
			parentPK = stmt.Schema.PrimaryFields[0].DBName
		})
		if parentErr != nil {
			return parentErr
		}
		q := authorize(tx.Model(new(P)))
		if q == nil {
			return fmt.Errorf("parent scope returned nil")
		}
		return q.Clauses(clause.Locking{Strength: "UPDATE"}).Where(clause.Eq{Column: clause.Column{Table: clause.CurrentTable, Name: parentPK}, Value: parentID}).First(new(P)).Error
	}, Scope: func(tx *gorm.DB) *gorm.DB {
		sf, err := resolveChildFK(tx)
		if err != nil || sf == nil {
			return nil
		}
		return tx.Where(clause.Eq{Column: clause.Column{Table: clause.CurrentTable, Name: sf.DBName}, Value: parentID})
	}, Seed: func(ctx context.Context, tx *gorm.DB) (T, error) {
		var item T
		sf, err := resolveChildFK(tx)
		if err != nil {
			return item, err
		}
		err = sf.Set(ctx, reflect.ValueOf(&item), parentID)
		return item, err
	}}
}

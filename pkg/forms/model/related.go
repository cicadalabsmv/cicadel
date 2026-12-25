package model

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"sync"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

// Related validates a foreign-key value against an authorized set of R rows.
// Attach it to Field.Check. Nil optional keys are accepted; Required controls
// whether empty input is allowed. A share lock keeps the selected row from being
// deleted or changed until the form transaction ends. Scope must enforce the
// caller's tenant/permission policy and must not change tables or projections.
func Related[R any](input string, scope Scope) func(context.Context, *gorm.DB, any) error {
	isStruct := reflect.TypeFor[R]().Kind() == reflect.Struct
	var (
		pkOnce sync.Once
		pkCol  string
		table  string
		pkErr  error
	)
	return func(ctx context.Context, tx *gorm.DB, value any) error {
		if scope == nil {
			return fmt.Errorf("related field requires an authorization scope")
		}
		if !isStruct {
			return fmt.Errorf("related model must be a struct")
		}
		rv := reflect.ValueOf(value)
		if !rv.IsValid() {
			return fmt.Errorf("related value must be a scalar key")
		}
		if rv.Kind() == reflect.Pointer {
			if rv.IsNil() {
				return nil
			}
			rv = rv.Elem()
		}
		switch rv.Kind() {
		case reflect.String, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		default:
			return fmt.Errorf("related value must be a scalar key")
		}
		pkOnce.Do(func() {
			stmt := &gorm.Statement{DB: tx}
			if err := stmt.Parse(new(R)); err != nil {
				pkErr = err
				return
			}
			if len(stmt.Schema.PrimaryFields) != 1 {
				pkErr = fmt.Errorf("related model requires one primary key")
				return
			}
			pkCol = stmt.Schema.PrimaryFields[0].DBName
			table = stmt.Schema.Table
		})
		if pkErr != nil {
			return pkErr
		}
		query := scope(tx.WithContext(ctx).Model(new(R)))
		if query == nil {
			return fmt.Errorf("related authorization scope returned nil")
		}
		var one int
		query = query.Select("1").
			Clauses(clause.Locking{Strength: "SHARE"}).
			Where(clause.Eq{Column: clause.Column{Table: clause.CurrentTable, Name: pkCol}, Value: rv.Interface()}).
			Limit(1)

		// A formset supplies fresh storage for a single transaction. Never
		// share results across validators, transactions or different scopes.
		var cache *sync.Map
		// A custom driver.Valuer can bind different SQL values for the
		// same Go value. Stick to built-in scalar keys on this transaction.
		if rv.Type().PkgPath() == "" && !query.DryRun {
			cache = relatedLocks(tx, query, table)
		}
		key := relatedKey{&pkOnce, rv.Interface()}
		if cache != nil {
			if previous, ok := cache.Load(key); ok && ctx.Err() == nil {
				// Let GORM resolve deferred scopes and model predicates too.
				probe := query.Session(&gorm.Session{DryRun: true, Logger: logger.Discard}).Take(&one)
				if errors.Is(probe.Error, gorm.ErrRecordNotFound) {
					return Errors{input: "Select an available related record."}
				}
				if probe.Error != nil {
					return probe.Error
				}
				if current, ok := lockScope(probe, table); ok && current == previous {
					return nil
				}
			}
		}
		result := query.Take(&one)
		err := result.Error
		if cache != nil && err == nil && result.RowsAffected == 1 && !result.DryRun {
			if predicate, ok := lockScope(result, table); ok {
				cache.Store(key, predicate)
			}
		}
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return Errors{input: "Select an available related record."}
		}
		return err
	}
}

// Keep the cache on the exact formset transaction handle. GORM copies
// settings into derived sessions, including nested savepoints, so use the
// handle as part of the key. A formset can change its own table between rows.
type relatedCacheKey struct{ tx *gorm.DB }

func relatedLocks(tx, query *gorm.DB, table string) *sync.Map {
	writing, _ := tx.Get("cicadel:formsets:related")
	if writing == nil || writing == table {
		return nil
	}
	if pool, ok := tx.Statement.ConnPool.(gorm.TxCommitter); !ok || !reflect.TypeOf(pool).Comparable() || tx.Statement.ConnPool != query.Statement.ConnPool {
		return nil
	}
	key := relatedCacheKey{tx}
	cache, ok := tx.Statement.Settings.Load(key)
	if !ok {
		cache, _ = tx.Statement.Settings.LoadOrStore(key, new(sync.Map))
	}
	return cache.(*sync.Map)
}

type relatedKey struct {
	validator *sync.Once
	value     any
}

type relatedScope struct {
	predicate string
	value     any
}

var columnEquality = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z_0-9]*[ ]*=[ ]*\?$`)

// A share lock protects values on the selected row, not subqueries, joins
// or volatile expressions. Reuse only plain lookups, optionally restricted
// by one column equal to an immutable scalar (such as a tenant ID).
func lockScope(db *gorm.DB, table string) (relatedScope, bool) {
	stmt := db.Statement
	var scope relatedScope
	// SELECT, FROM, WHERE, LIMIT and FOR are the only expected clauses.
	limit, ok := stmt.Clauses["LIMIT"].Expression.(clause.Limit)
	if !ok || limit.Offset != 0 || stmt.Table != table || stmt.TableExpr != nil || len(stmt.Joins) != 0 || len(stmt.Clauses) != 5 {
		return scope, false
	}
	where, ok := stmt.Clauses["WHERE"].Expression.(clause.Where)
	if !ok || len(where.Exprs) < 1 || len(where.Exprs) > 2 {
		return scope, false
	}
	if _, ok := where.Exprs[len(where.Exprs)-1].(clause.Eq); !ok {
		return scope, false
	}
	if len(where.Exprs) == 1 {
		return scope, true
	}
	expr, ok := where.Exprs[0].(clause.Expr)
	if !ok || !columnEquality.MatchString(expr.SQL) || len(expr.Vars) != 1 {
		return scope, false
	}
	switch expr.Vars[0].(type) {
	case string, bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		scope.predicate, scope.value = expr.SQL, expr.Vars[0]
		return scope, true
	}
	return scope, false
}

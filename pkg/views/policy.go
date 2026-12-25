package views

import (
	"net/http"

	"github.com/cicadalabsmv/cicadel/pkg/database"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Operation identifies a resource operation checked by a Policy or Authorize callback.
type Operation string

const (
	ActionList   Operation = "list"
	ActionView   Operation = "view"
	ActionCreate Operation = "create"
	ActionUpdate Operation = "update"
	ActionDelete Operation = "delete"
)

// Policy controls access to a Resource[T]. A nil object indicates a
// collection-level check (for example ActionList, pre-checking ActionCreate, or
// collection actions). Object-level checks always pass a non-nil *T.
type Policy[T any] interface {
	Allows(r *http.Request, action Operation, obj *T) bool
}

// PolicyFunc adapts a plain authorization function to Policy[T]. A nil
// function denies every operation.
type PolicyFunc[T any] func(r *http.Request, action Operation, obj *T) bool

// Allows implements Policy[T].
func (f PolicyFunc[T]) Allows(r *http.Request, action Operation, obj *T) bool {
	return f != nil && f(r, action, obj)
}

// PolicyAuthenticated returns a fail-closed Policy[T] that permits every
// operation when isAuth(r) returns true. A nil predicate denies all requests.
func PolicyAuthenticated[T any](isAuth func(*http.Request) bool) Policy[T] {
	return PolicyFunc[T](func(r *http.Request, _ Operation, _ *T) bool {
		return isAuth != nil && isAuth(r)
	})
}

// PolicyOwner returns a fail-closed Policy[T] for user-owned resources:
// requests with a positive userID(r) may list and create, and may view, update,
// or delete records whose ownerID(obj) matches userID(r).
func PolicyOwner[T any](userID func(*http.Request) int64, ownerID func(*T) int64) Policy[T] {
	return PolicyFunc[T](func(r *http.Request, _ Operation, obj *T) bool {
		if userID == nil || ownerID == nil {
			return false
		}
		uid := userID(r)
		if uid <= 0 {
			return false
		}
		if obj == nil {
			return true
		}
		return ownerID(obj) == uid
	})
}

// PolicyPublicReadAuthWrite returns a Policy[T] that allows public ActionList
// and ActionView requests while delegating all write and custom actions to
// canWrite (which receives nil for collection-level checks and non-nil *T for
// object-level checks). A nil canWrite denies all mutations.
func PolicyPublicReadAuthWrite[T any](canWrite func(*http.Request, *T) bool) Policy[T] {
	return PolicyFunc[T](func(r *http.Request, action Operation, obj *T) bool {
		switch action {
		case ActionList, ActionView:
			return true
		default:
			return canWrite != nil && canWrite(r, obj)
		}
	})
}

// TenantScope returns a fail-closed Scope restricting queries to rows whose
// tenant column (default "tenant_id", or column[0] as a DB column or Go struct
// field name) equals the positive ID returned by tenantID(r). Requests without
// a positive tenant ID or with an invalid column name match zero rows.
func TenantScope[T any](tenantID func(*http.Request) int64, column ...string) Scope {
	col := "tenant_id"
	if len(column) > 0 && column[0] != "" {
		col = column[0]
	}
	return func(r *http.Request, db *gorm.DB) *gorm.DB {
		if db == nil || tenantID == nil {
			return failClosedScope(db)
		}
		id := tenantID(r)
		if id <= 0 {
			return failClosedScope(db)
		}
		resolved := col
		if db.Statement != nil && db.Statement.Schema != nil {
			if sf := db.Statement.Schema.FieldsByName[col]; sf != nil && sf.DBName != "" {
				resolved = sf.DBName
			} else if sf := db.Statement.Schema.FieldsByDBName[col]; sf != nil && sf.DBName != "" {
				resolved = sf.DBName
			}
		}
		if !database.ValidIdent(resolved) {
			return failClosedScope(db)
		}
		return db.Where(clause.Eq{
			Column: clause.Column{Table: clause.CurrentTable, Name: resolved},
			Value:  id,
		})
	}
}

func failClosedScope(db *gorm.DB) *gorm.DB {
	if db == nil {
		return nil
	}
	return db.Where("1 = 0")
}

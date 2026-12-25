package accounts

import (
	"net/http"

	"github.com/cicadalabsmv/cicadel/pkg/api"
	"github.com/cicadalabsmv/cicadel/pkg/views"
)

func webPermission(permModel string, action views.Operation) string {
	switch action {
	case views.ActionList, views.ActionView:
		return permModel + ".view"
	case views.ActionCreate:
		return permModel + ".add"
	case views.ActionUpdate:
		return permModel + ".change"
	case views.ActionDelete:
		return permModel + ".delete"
	default:
		return permModel + "." + string(action)
	}
}

// WebPolicy adapts accounts model permissions (<permModel>.view/add/change/delete)
// and a typed ObjectPolicy[T] into a fail-closed views.Policy[T] for
// views.Resource[T]. A nil service, empty permModel, or nil objectPolicy denies
// object access. Model permissions never bypass objectPolicy.
func WebPolicy[T any](s *Service, permModel string, policy ObjectPolicy[T]) views.Policy[T] {
	return views.PolicyFunc[T](func(r *http.Request, action views.Operation, object *T) bool {
		if s == nil || permModel == "" {
			return false
		}
		permission := webPermission(permModel, action)
		user := CurrentUser(r.Context())
		if !user.IsAuthenticated() {
			if id, ok := api.FromContext(r.Context()); ok && id.User > 0 {
				if id.Permission != nil {
					allowed, err := id.Permission(r.Context(), permission)
					if err != nil || !allowed {
						return false
					}
					if object == nil {
						return true
					}
					if policy == nil {
						return false
					}
					allowed, err = policy.Allows(r.Context(), User{ID: id.User, Active: true}, permission, object)
					return err == nil && allowed
				}
				user = User{ID: id.User, Active: true}
			}
		}
		allowed, err := AuthorizeObject(r.Context(), s, user, permission, object, policy)
		return err == nil && allowed
	})
}

// WebStaffPolicy returns a fail-closed views.Policy[T] for staff-only web
// resources outside /admin/. Access requires an authenticated, active user with
// User.Staff == true and the matching <permModel>.view/add/change/delete
// permission (active superusers with Staff == true hold all permissions).
func WebStaffPolicy[T any](s *Service, permModel string) views.Policy[T] {
	return views.PolicyFunc[T](func(r *http.Request, action views.Operation, _ *T) bool {
		if s == nil || permModel == "" {
			return false
		}
		user, ok := UserFromContext(r.Context())
		if !ok || user.ID == 0 || !user.Active || !user.Staff {
			return false
		}
		allowed, err := user.HasPerm(r.Context(), s, webPermission(permModel, action))
		return err == nil && allowed
	})
}

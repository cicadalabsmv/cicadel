package accounts

import (
	"errors"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/cicadalabsmv/cicadel/pkg/admin"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
	field "github.com/cicadalabsmv/cicadel/pkg/ui/form"
	"github.com/lib/pq"
	"gorm.io/gorm"
)

// userPermissionsInline reuses the typed permission editor for direct grants.
func userPermissionsInline(site *admin.Site) admin.Inline[User] {
	return admin.Inline[User]{
		Render: func(r *http.Request, db *gorm.DB, obj *User, submitted url.Values, saveErr error) (ui.Content, error) {
			slugs := site.Models()
			standard := map[string]bool{}
			for _, slug := range slugs {
				for _, action := range standardAdminActions {
					standard[admin.Permission(slug, action)] = true
				}
			}
			adminStandard := maps.Clone(standard)
			catalog, err := loadCatalogPermissions(r.Context(), db)
			if err != nil {
				return ui.Content{}, err
			}
			for _, entry := range catalog {
				standard[entry.Permission] = true
			}
			selected := map[string]bool{}
			customValue := ""
			if submitted != nil {
				for _, perm := range submitted["permissions"] {
					selected[perm] = true
				}
				customValue = submitted.Get("custom_permissions")
			} else if obj != nil && obj.ID != 0 {
				var current []string
				if err := db.WithContext(r.Context()).Raw("SELECT permission FROM accounts_user_permissions WHERE user_id=? ORDER BY permission", obj.ID).Scan(&current).Error; err != nil {
					return ui.Content{}, err
				}
				var custom []string
				for _, perm := range current {
					if standard[perm] {
						selected[perm] = true
					} else {
						custom = append(custom, perm)
					}
				}
				customValue = strings.Join(custom, "\n")
			}
			p := adminPermissionsProps{Models: make([]adminPermissionModel, 0, len(slugs)), Custom: field.FieldProps{ID: "admin-user-custom-permissions", Name: "custom_permissions", Label: "Additional direct permissions", Value: customValue, Multiline: true, Help: "One exact permission per line."}}
			for _, slug := range slugs {
				m := adminPermissionModel{Slug: slug}
				for _, action := range standardAdminActions {
					perm := admin.Permission(slug, action)
					m.Permissions = append(m.Permissions, adminPermissionOption{Value: perm, Label: perm, Checked: selected[perm]})
				}
				p.Models = append(p.Models, m)
			}
			p.Models = appendCatalogOptions(p.Models, catalog, adminStandard, selected)
			var fieldErr *adminInlineError
			if errors.As(saveErr, &fieldErr) {
				switch fieldErr.Field {
				case "custom_permissions":
					p.Custom.Error = fieldErr.Message
				case "permissions":
					p.Error = fieldErr.Message
				}
			}
			return ui.Fragment(adminGroupPermissionsEditor(p)), nil
		},
		Save: func(r *http.Request, tx *gorm.DB, saved *User, values url.Values) error {
			rawPerms := values["permissions"]
			rawCustom := values.Get("custom_permissions")
			if values.Get("permissions_present") == "" && len(rawPerms) == 0 && rawCustom == "" {
				return nil
			}
			if len(values["custom_permissions"]) > 1 {
				return &adminInlineError{Field: "custom_permissions", Message: "Submit one permissions value."}
			}
			var perms []string
			for _, raw := range rawPerms {
				if err := validatePermission(raw); err != nil {
					return &adminInlineError{Field: "permissions", Message: err.Error()}
				}
				perms = append(perms, raw)
			}
			for _, line := range strings.Split(rawCustom, "\n") {
				perm := strings.TrimSpace(line)
				if perm == "" {
					continue
				}
				if err := validatePermission(perm); err != nil {
					return &adminInlineError{Field: "custom_permissions", Message: err.Error()}
				}
				perms = append(perms, perm)
			}
			slices.Sort(perms)
			perms = slices.Compact(perms)
			if len(perms) > maxAdminPermissions {
				return &adminInlineError{Field: "permissions", Message: "Assign at most 500 permissions to a user."}
			}
			var before []string
			if err := tx.Raw("SELECT permission FROM accounts_user_permissions WHERE user_id=? ORDER BY permission", saved.ID).Scan(&before).Error; err != nil {
				return err
			}
			if slices.Equal(before, perms) {
				return nil
			}
			if err := tx.Exec("DELETE FROM accounts_user_permissions WHERE user_id=?", saved.ID).Error; err != nil {
				return err
			}
			if len(perms) > 0 {
				if err := tx.Exec(`INSERT INTO accounts_user_permissions(user_id,permission)
 SELECT ?, unnest(?::text[]) ON CONFLICT DO NOTHING`, saved.ID, pq.Array(perms)).Error; err != nil {
					return err
				}
			}
			if err := deleteSessions(tx, "user_id=?", saved.ID); err != nil {
				return err
			}
			return recordGrantChange(r.Context(), GrantChange{Kind: "user_set", UserID: saved.ID, Permission: strings.Join(perms, ","), Added: true, Tx: tx})
		},
	}
}

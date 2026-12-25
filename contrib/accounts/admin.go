package accounts

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/cicadalabsmv/cicadel/pkg/admin"
	"github.com/cicadalabsmv/cicadel/pkg/forms/model"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
	field "github.com/cicadalabsmv/cicadel/pkg/ui/form"
	"github.com/lib/pq"
	"gorm.io/gorm"
)

// AdminStaff is the admin.Staff policy for accounts users. Staff members are
// signed-in, active users with the Staff flag (SetStaff); superusers need the
// flag too, as in Django. Permissions are the admin.Permission strings granted
// to the member's groups (Grant), and an active superuser holds all of them.
//
// The signed-in user comes from Browser.Middleware (or the bearer-token
// Middleware), so install it in admin.SiteConfig.Middleware. During an
// impersonation the member is the impersonated user, and Member.Impersonator
// names the superuser so the admin log records both.
func AdminStaff(s *Service) admin.Staff { return adminStaff{s} }

type adminStaff struct{ service *Service }

func (adminStaff) Member(r *http.Request) (admin.Member, bool) {
	user, ok := UserFromContext(r.Context())
	if !ok || user.ID == 0 || !user.Active || !user.Staff {
		return admin.Member{}, false
	}
	m := admin.Member{ID: user.ID, Name: user.Username}
	if actor, ok := ImpersonatorFromContext(r.Context()); ok {
		m.ImpersonatorID, m.Impersonator = actor.ID, actor.Username
	}
	return m, true
}

func (p adminStaff) HasPermission(ctx context.Context, m admin.Member, permission string) (bool, error) {
	return p.service.HasPermission(ctx, m.ID, permission)
}

const (
	maxAdminGroups      = 500
	maxAdminPermissions = 500
	maxPermissionRunes  = 200
)

type adminInlineError struct {
	Field   string
	Message string
}

func (e *adminInlineError) Error() string     { return e.Message }
func (e *adminInlineError) FormError() string { return e.Message }

type adminActionError string

func (e adminActionError) Error() string     { return string(e) }
func (e adminActionError) FormError() string { return string(e) }

type adminPasswordProps struct {
	Password field.FieldProps
	Confirm  field.FieldProps
}

type adminGroupOption struct {
	ID      string
	Name    string
	Checked bool
}

type adminGroupsProps struct {
	Options []adminGroupOption
	Error   string
}

type adminPermissionOption struct {
	Value   string
	Label   string
	Checked bool
}

type adminPermissionModel struct {
	Slug        string
	Permissions []adminPermissionOption
}

type adminPermissionsProps struct {
	Models []adminPermissionModel
	Custom field.FieldProps
	Error  string
}

// RegisterAdmin registers the accounts Users ("users") and Groups ("groups")
// models on site.
//
// Users keep the security invariants of Service: password hashes are never
// exposed; creating a user requires a password validated by Service.Options and
// emits UserCreated; setting a new password revokes sessions and recovery tokens
// and emits PasswordChanged; disabling a user or removing superuser ends
// impersonations and revokes credentials in the same transaction, matching
// SetActive and SetSuperuser; deleting a user ends open impersonations; only
// active superusers may create, edit, delete or grant the Superuser flag; and
// staff cannot delete themselves.
//
// Groups manage named permission sets and edit both standard admin permissions
// for every model registered on site and any custom permission strings.
func RegisterAdmin(site *admin.Site, service *Service) error {
	if site == nil || service == nil {
		return errors.New("accounts: RegisterAdmin requires a site and service")
	}
	if err := registerUsersAdmin(site, service); err != nil {
		return err
	}
	return registerGroupsAdmin(site)
}

func registerUsersAdmin(site *admin.Site, service *Service) error {
	return admin.Register(site, admin.Config[User]{
		Slug:  "users",
		Title: "Users",
		Label: func(u *User) string { return u.Username },
		Fields: []admin.Field{
			{Name: "Username", Required: true, MaxLength: 255},
			{Name: "Active"},
			{Name: "Staff"},
			{Name: "Superuser"},
		},
		Scope: func(_ *http.Request, db *gorm.DB) *gorm.DB { return db },
		Authorize: func(r *http.Request, action admin.Action, obj *User) bool {
			actor, ok := UserFromContext(r.Context())
			if !ok || !actor.Active || !actor.Staff {
				return false
			}
			if obj == nil {
				return true
			}
			switch action {
			case admin.List, admin.View:
				return true
			case admin.Delete:
				if obj.ID != 0 && obj.ID == actor.ID {
					return false
				}
				return actor.Superuser || !obj.Superuser
			default:
				return actor.Superuser || !obj.Superuser
			}
		},
		Model: model.Config[User]{
			AfterSave: func(ctx context.Context, tx *gorm.DB, saved *User) error {
				if !saved.Active {
					return service.revokeInactiveTx(ctx, tx, saved.ID)
				}
				if !saved.Superuser {
					return service.endImpersonations(ctx, tx, "actor_id=?", saved.ID)
				}
				return nil
			},
		},
		Record: func(r *http.Request, tx *gorm.DB, change admin.Change) error {
			switch change.Action {
			case admin.Create:
				var created User
				if err := tx.First(&created, change.Key).Error; err != nil {
					return err
				}
				return UserCreated.Emit(r.Context(), UserCreation{User: created, Tx: tx})
			case admin.Update:
				if change.BulkAction == "" && r.PostForm.Get("password") != "" {
					return PasswordChanged.Emit(r.Context(), PasswordChange{UserID: change.Key, Reset: true, Tx: tx})
				}
			case admin.Delete:
				return service.endImpersonations(r.Context(), tx, "(actor_id=? OR target_id=?)", change.Key, change.Key)
			}
			return nil
		},
		Search: []string{"Username"},
		Filters: []admin.Filter{
			{Name: "Active"},
			{Name: "Staff"},
			{Name: "Superuser"},
		},
		Ordering:     []string{"Username", "Active", "Staff", "Superuser"},
		DefaultOrder: "Username",
		Actions: []admin.BulkAction[User]{
			admin.DeleteSelected[User](),
			{
				Name:       "deactivate",
				Label:      "Deactivate selected",
				Permission: admin.Update,
				Run:        service.deactivateUsers,
			},
			{
				Name:       "activate",
				Label:      "Activate selected",
				Permission: admin.Update,
				Run: func(r *http.Request, tx *gorm.DB, users []*User) error {
					ids := make([]int64, len(users))
					for i, u := range users {
						ids[i] = u.ID
					}
					return tx.Model(&User{}).Where("id IN ?", ids).Update("active", true).Error
				},
			},
		},
		Inlines: []admin.Inline[User]{
			userPasswordInline(service),
			userGroupsInline(),
			userPermissionsInline(site),
		},
	})
}

// The admin bulk handler has locked and authorized every user in ID order.
func (s *Service) deactivateUsers(r *http.Request, tx *gorm.DB, users []*User) error {
	actor, _ := UserFromContext(r.Context())
	ids := make([]int64, len(users))
	for i, u := range users {
		if u.ID == actor.ID {
			return adminActionError("You cannot deactivate your own account in a bulk action.")
		}
		ids[i] = u.ID
	}
	if err := tx.Model(&User{}).Where("id IN ?", ids).Update("active", false).Error; err != nil {
		return err
	}
	return s.revokeInactiveTx(r.Context(), tx, ids...)
}

func userPasswordInline(service *Service) admin.Inline[User] {
	return admin.Inline[User]{
		Render: func(r *http.Request, _ *gorm.DB, _ *User, _ url.Values, saveErr error) (ui.Content, error) {
			creating := r.PathValue("id") == ""
			var fieldErr *adminInlineError
			errors.As(saveErr, &fieldErr)
			passwordLabel := "New password"
			help := "Leave blank to keep the current password. Use 12–72 bytes. Setting a password signs out every session."
			if service.options.StandardPasswordValidators {
				help = "Leave blank to keep the current password. Use at least 12 characters. Setting a password signs out every session."
			}
			if creating {
				passwordLabel = "Password"
				help = "Use 12–72 bytes."
				if service.options.StandardPasswordValidators {
					help = "Use at least 12 characters."
				}
			}
			p := adminPasswordProps{
				Password: field.FieldProps{
					ID:           "admin-password",
					Name:         "password",
					Label:        passwordLabel,
					Type:         "password",
					Autocomplete: "new-password",
					Required:     creating,
					Help:         help,
				},
				Confirm: field.FieldProps{
					ID:           "admin-confirm-password",
					Name:         "confirm_password",
					Label:        "Confirm password",
					Type:         "password",
					Autocomplete: "new-password",
					Required:     creating,
				},
			}
			if fieldErr != nil {
				switch fieldErr.Field {
				case "password":
					p.Password.Error = fieldErr.Message
				case "confirm_password":
					p.Confirm.Error = fieldErr.Message
				}
			}
			return ui.Fragment(adminPasswordEditor(p)), nil
		},
		Save: func(r *http.Request, tx *gorm.DB, saved *User, values url.Values) error {
			creating := r.PathValue("id") == ""
			if len(values["password"]) > 1 || len(values["confirm_password"]) > 1 {
				return &adminInlineError{Field: "password", Message: "Submit one password value."}
			}
			password := values.Get("password")
			confirm := values.Get("confirm_password")
			if creating && password == "" {
				return &adminInlineError{Field: "password", Message: "This field is required."}
			}
			if !creating && password == "" && confirm == "" {
				return nil
			}
			if password != confirm {
				return &adminInlineError{Field: "confirm_password", Message: "Passwords do not match."}
			}
			hash, err := service.hashForUser(r.Context(), password, *saved)
			if err != nil {
				if !service.options.StandardPasswordValidators && service.hashers()[0].Name() == "bcrypt" && service.options.MinimumPasswordLength == 0 && len(service.options.PasswordValidators) == 0 {
					if len(password) < 12 || len(password) > 72 {
						return &adminInlineError{Field: "password", Message: "Password must contain 12–72 bytes."}
					}
					if service.options.Policy != nil {
						return &adminInlineError{Field: "password", Message: "Password does not meet the password policy."}
					}
				}
				return &adminInlineError{Field: "password", Message: err.Error()}
			}
			if creating {
				if err := tx.Model(&User{}).Where("id=?", saved.ID).Update("password_hash", hash).Error; err != nil {
					return err
				}
				saved.PasswordHash = hash
				return nil
			}
			if err := replacePassword(tx, saved.ID, hash); err != nil {
				return err
			}
			saved.PasswordHash = hash
			return nil
		},
	}
}

func userGroupsInline() admin.Inline[User] {
	return admin.Inline[User]{
		Render: func(r *http.Request, db *gorm.DB, obj *User, submitted url.Values, saveErr error) (ui.Content, error) {
			var groups []Group
			if err := db.WithContext(r.Context()).Order("name ASC, id ASC").Find(&groups).Error; err != nil {
				return ui.Content{}, err
			}
			selected := map[int64]bool{}
			if submitted != nil {
				for _, raw := range submitted["groups"] {
					if id, err := strconv.ParseInt(raw, 10, 64); err == nil && id > 0 {
						selected[id] = true
					}
				}
			} else if obj != nil && obj.ID != 0 {
				var ids []int64
				if err := db.WithContext(r.Context()).Raw("SELECT group_id FROM accounts_memberships WHERE user_id=?", obj.ID).Scan(&ids).Error; err != nil {
					return ui.Content{}, err
				}
				for _, id := range ids {
					selected[id] = true
				}
			}
			p := adminGroupsProps{Options: make([]adminGroupOption, 0, len(groups))}
			for _, g := range groups {
				p.Options = append(p.Options, adminGroupOption{
					ID:      strconv.FormatInt(g.ID, 10),
					Name:    g.Name,
					Checked: selected[g.ID],
				})
			}
			var fieldErr *adminInlineError
			if errors.As(saveErr, &fieldErr) && fieldErr.Field == "groups" {
				p.Error = fieldErr.Message
			}
			return ui.Fragment(adminUserGroupsEditor(p)), nil
		},
		Save: func(r *http.Request, tx *gorm.DB, saved *User, values url.Values) error {
			rawIDs := values["groups"]
			if values.Get("groups_present") == "" && len(rawIDs) == 0 {
				return nil
			}
			if len(rawIDs) > maxAdminGroups {
				return &adminInlineError{Field: "groups", Message: "Select at most 500 groups."}
			}
			ids := make([]int64, 0, len(rawIDs))
			for _, raw := range rawIDs {
				id, err := strconv.ParseInt(raw, 10, 64)
				if err != nil || id <= 0 {
					return &adminInlineError{Field: "groups", Message: "Select valid groups."}
				}
				ids = append(ids, id)
			}
			slices.Sort(ids)
			ids = slices.Compact(ids)
			if len(ids) > 0 {
				var existing int64
				if err := tx.Model(&Group{}).Where("id IN ?", ids).Count(&existing).Error; err != nil {
					return err
				}
				if existing != int64(len(ids)) {
					return &adminInlineError{Field: "groups", Message: "One or more selected groups are no longer available."}
				}
			}
			var before []int64
			if err := tx.Raw("SELECT group_id FROM accounts_memberships WHERE user_id=? ORDER BY group_id", saved.ID).Scan(&before).Error; err != nil {
				return err
			}
			if slices.Equal(before, ids) {
				return nil
			}
			if err := tx.Exec("DELETE FROM accounts_memberships WHERE user_id=?", saved.ID).Error; err != nil {
				return err
			}
			if len(ids) > 0 {
				if err := tx.Exec(`INSERT INTO accounts_memberships(group_id,user_id)
 SELECT unnest(?::bigint[]), ? ON CONFLICT DO NOTHING`, pq.Array(ids), saved.ID).Error; err != nil {
					return err
				}
			}
			if err := deleteSessions(tx, "user_id=?", saved.ID); err != nil {
				return err
			}
			return recordGrantChange(r.Context(), GrantChange{Kind: "membership_set", UserID: saved.ID, Permission: fmt.Sprint(ids), Added: true, Tx: tx})
		},
	}
}

func registerGroupsAdmin(site *admin.Site) error {
	return admin.Register(site, admin.Config[Group]{
		Slug:         "groups",
		Title:        "Groups",
		Label:        func(g *Group) string { return g.Name },
		Fields:       []admin.Field{{Name: "Name", Required: true, MaxLength: 255}},
		Scope:        func(_ *http.Request, db *gorm.DB) *gorm.DB { return db },
		Search:       []string{"Name"},
		Ordering:     []string{"Name"},
		DefaultOrder: "Name",
		Actions:      []admin.BulkAction[Group]{admin.DeleteSelected[Group]()},
		Inlines:      []admin.Inline[Group]{groupPermissionsInline(site)},
	})
}

var standardAdminActions = []admin.Action{admin.View, admin.Create, admin.Update, admin.Delete}

func groupPermissionsInline(site *admin.Site) admin.Inline[Group] {
	return admin.Inline[Group]{
		Render: func(r *http.Request, db *gorm.DB, obj *Group, submitted url.Values, saveErr error) (ui.Content, error) {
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
			var customValue string
			if submitted != nil {
				for _, perm := range submitted["permissions"] {
					selected[perm] = true
				}
				customValue = submitted.Get("custom_permissions")
			} else if obj != nil && obj.ID != 0 {
				var current []string
				if err := db.WithContext(r.Context()).Raw("SELECT permission FROM accounts_permissions WHERE group_id=? ORDER BY permission ASC", obj.ID).Scan(&current).Error; err != nil {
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
			p := adminPermissionsProps{
				Models: make([]adminPermissionModel, 0, len(slugs)),
				Custom: field.FieldProps{
					ID:        "admin-custom-permissions",
					Name:      "custom_permissions",
					Label:     "Additional permissions",
					Value:     customValue,
					Multiline: true,
					Help:      "One permission string per line (for example custom bulk actions or app permissions).",
				},
			}
			for _, slug := range slugs {
				m := adminPermissionModel{Slug: slug}
				for _, action := range standardAdminActions {
					perm := admin.Permission(slug, action)
					m.Permissions = append(m.Permissions, adminPermissionOption{
						Value:   perm,
						Label:   perm,
						Checked: selected[perm],
					})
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
		Save: func(r *http.Request, tx *gorm.DB, saved *Group, values url.Values) error {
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
				return &adminInlineError{Field: "permissions", Message: "Assign at most 500 permissions to a group."}
			}
			var before []string
			if err := tx.Raw("SELECT permission FROM accounts_permissions WHERE group_id=? ORDER BY permission", saved.ID).Scan(&before).Error; err != nil {
				return err
			}
			if slices.Equal(before, perms) {
				return nil
			}
			if err := lockGroupMembers(tx, saved.ID); err != nil {
				return err
			}
			if err := tx.Exec("DELETE FROM accounts_permissions WHERE group_id=?", saved.ID).Error; err != nil {
				return err
			}
			if len(perms) > 0 {
				if err := tx.Exec(`INSERT INTO accounts_permissions(group_id,permission)
 SELECT ?, unnest(?::text[]) ON CONFLICT DO NOTHING`, saved.ID, pq.Array(perms)).Error; err != nil {
					return err
				}
			}
			if err := deleteSessions(tx, "user_id IN (SELECT user_id FROM accounts_memberships WHERE group_id=?)", saved.ID); err != nil {
				return err
			}
			return recordGrantChange(r.Context(), GrantChange{Kind: "group_set", GroupID: saved.ID, Permission: strings.Join(perms, ","), Added: true, Tx: tx})
		},
	}
}

func validatePermission(permission string) error {
	if permission == "" || !utf8.ValidString(permission) || utf8.RuneCountInString(permission) > maxPermissionRunes {
		return errors.New("Permissions must be valid text of 1 to 200 characters.")
	}
	for _, r := range permission {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return errors.New("Permissions must not contain spaces or control characters.")
		}
	}
	return nil
}

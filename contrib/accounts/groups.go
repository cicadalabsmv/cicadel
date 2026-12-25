package accounts

import (
	"context"
	"gorm.io/gorm"
	"strings"
)

// Group is a named set of permissions in accounts_groups.
type Group struct {
	ID   int64
	Name string
}

func (Group) TableName() string { return "accounts_groups" }

// BeforeDelete revokes member sessions before GORM cascades memberships. Admin
// single and bulk deletion both use GORM and therefore share this behavior.
func (g *Group) BeforeDelete(tx *gorm.DB) error {
	if g.ID == 0 {
		return nil
	}
	var locked int64
	if err := tx.Raw(lockedSelect(tx, "SELECT id FROM accounts_groups WHERE id=?"), g.ID).Scan(&locked).Error; err != nil {
		return err
	}
	if locked == 0 {
		return gorm.ErrRecordNotFound
	}
	if err := lockGroupMembers(tx, g.ID); err != nil {
		return err
	}
	var perms []string
	if err := tx.Raw("SELECT permission FROM accounts_permissions WHERE group_id=? ORDER BY permission", g.ID).Scan(&perms).Error; err != nil {
		return err
	}
	if err := deleteSessions(tx, "user_id IN (SELECT user_id FROM accounts_memberships WHERE group_id=?)", g.ID); err != nil {
		return err
	}
	return recordGrantChange(tx.Statement.Context, GrantChange{Kind: "group_delete", GroupID: g.ID, Permission: strings.Join(perms, ","), Tx: tx})
}

func (s *Service) CreateGroup(ctx context.Context, name string) (int64, error) {
	var id int64
	err := s.options.DB.WithContext(ctx).Raw("INSERT INTO accounts_groups(name) VALUES(?) RETURNING id", name).Scan(&id).Error
	return id, err
}
func (s *Service) AddMember(ctx context.Context, group, user int64) error {
	return s.changeGrant(ctx, "membership", group, user, "", true)
}
func (s *Service) RemoveMember(ctx context.Context, group, user int64) error {
	return s.changeGrant(ctx, "membership", group, user, "", false)
}
func (s *Service) Grant(ctx context.Context, group int64, permission string) error {
	return s.changeGrant(ctx, "group", group, 0, permission, true)
}
func (s *Service) Deny(ctx context.Context, group int64, permission string) error {
	return s.changeGrant(ctx, "group", group, 0, permission, false)
}

func (s *Service) GrantUser(ctx context.Context, user int64, permission string) error {
	return s.changeGrant(ctx, "user", 0, user, permission, true)
}
func (s *Service) DenyUser(ctx context.Context, user int64, permission string) error {
	return s.changeGrant(ctx, "user", 0, user, permission, false)
}

func (s *Service) changeGrant(ctx context.Context, kind string, group, user int64, permission string, add bool) error {
	return s.options.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if group != 0 {
			var locked int64
			if err := tx.Raw(lockedSelect(tx, "SELECT id FROM accounts_groups WHERE id=?"), group).Scan(&locked).Error; err != nil {
				return err
			}
			if locked == 0 {
				return gorm.ErrRecordNotFound
			}
		}
		if kind == "group" {
			if err := lockGroupMembers(tx, group); err != nil {
				return err
			}
		} else if user != 0 {
			var locked int64
			if err := tx.Raw(lockedSelect(tx, "SELECT id FROM accounts_users WHERE id=?"), user).Scan(&locked).Error; err != nil {
				return err
			}
			if locked == 0 {
				return gorm.ErrRecordNotFound
			}
		}
		var result *gorm.DB
		switch kind {
		case "membership":
			if add {
				result = tx.Exec("INSERT INTO accounts_memberships(group_id,user_id) VALUES(?,?) ON CONFLICT DO NOTHING", group, user)
			} else {
				result = tx.Exec("DELETE FROM accounts_memberships WHERE group_id=? AND user_id=?", group, user)
			}
		case "group":
			if add {
				result = tx.Exec("INSERT INTO accounts_permissions(group_id,permission) VALUES(?,?) ON CONFLICT DO NOTHING", group, permission)
			} else {
				result = tx.Exec("DELETE FROM accounts_permissions WHERE group_id=? AND permission=?", group, permission)
			}
		case "user":
			if add {
				result = tx.Exec("INSERT INTO accounts_user_permissions(user_id,permission) VALUES(?,?) ON CONFLICT DO NOTHING", user, permission)
			} else {
				result = tx.Exec("DELETE FROM accounts_user_permissions WHERE user_id=? AND permission=?", user, permission)
			}
		}
		if result.Error != nil || result.RowsAffected == 0 {
			return result.Error
		}
		if kind == "group" {
			if err := deleteSessions(tx, "user_id IN (SELECT user_id FROM accounts_memberships WHERE group_id=?)", group); err != nil {
				return err
			}
		} else {
			if err := deleteSessions(tx, "user_id=?", user); err != nil {
				return err
			}
		}
		return recordGrantChange(ctx, GrantChange{Kind: kind, GroupID: group, UserID: user, Permission: permission, Added: add, Tx: tx})
	})
}

func lockGroupMembers(tx *gorm.DB, group int64) error {
	var ids []int64
	return tx.Raw(lockedSelect(tx, "SELECT id FROM accounts_users WHERE id IN (SELECT user_id FROM accounts_memberships WHERE group_id=?) ORDER BY id"), group).Scan(&ids).Error
}

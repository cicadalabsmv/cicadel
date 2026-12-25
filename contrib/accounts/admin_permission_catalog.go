package accounts

import (
	"context"
	"gorm.io/gorm"
)

type catalogPermission struct{ Permission, Model string }

func loadCatalogPermissions(ctx context.Context, db *gorm.DB) ([]catalogPermission, error) {
	var entries []catalogPermission
	err := db.WithContext(ctx).Raw("SELECT permission,model FROM accounts_permission_catalog ORDER BY model,permission").Scan(&entries).Error
	return entries, err
}

func appendCatalogOptions(models []adminPermissionModel, entries []catalogPermission, adminStandard, selected map[string]bool) []adminPermissionModel {
	index := map[string]int{}
	for i, m := range models {
		index[m.Slug] = i
	}
	for _, entry := range entries {
		if adminStandard[entry.Permission] {
			continue
		}
		i, ok := index[entry.Model]
		if !ok {
			i = len(models)
			models = append(models, adminPermissionModel{Slug: entry.Model})
			index[entry.Model] = i
		}
		models[i].Permissions = append(models[i].Permissions, adminPermissionOption{Value: entry.Permission, Label: entry.Permission, Checked: selected[entry.Permission]})
	}
	return models
}

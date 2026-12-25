package redirects

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/cicadalabsmv/cicadel/pkg/admin"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/forms"
	model "github.com/cicadalabsmv/cicadel/pkg/forms/model"
	"gorm.io/gorm"
)

func statusChoices() []forms.Choice {
	return []forms.Choice{
		{Value: strconv.Itoa(http.StatusMovedPermanently), Label: "301 Moved Permanently"},
		{Value: strconv.Itoa(http.StatusFound), Label: "302 Found"},
		{Value: strconv.Itoa(http.StatusTemporaryRedirect), Label: "307 Temporary Redirect"},
		{Value: strconv.Itoa(http.StatusPermanentRedirect), Label: "308 Permanent Redirect"},
		{Value: strconv.Itoa(http.StatusGone), Label: "410 Gone"},
	}
}

func (s *Service) validateModelErrors(r Redirect) model.Errors {
	errs := model.Errors{}
	if msg := validateOldPath(r.OldPath); msg != "" {
		errs["OldPath"] = msg
	}
	if !ValidStatusCode(r.StatusCode) {
		errs["StatusCode"] = "Status code must be 301, 302, 307, 308, or 410."
	}
	if _, badStatus := errs["StatusCode"]; !badStatus {
		if msg := s.validateNewPath(r.OldPath, r.NewPath, r.StatusCode); msg != "" {
			errs["NewPath"] = msg
		}
	}
	return errs
}

// RegisterAdmin registers the Redirect model under slug "redirects" on site
// with validation, search, filters, ordering, bulk delete, and transactional
// post-commit cache invalidation.
func RegisterAdmin(site *admin.Site, service *Service) error {
	if site == nil || service == nil {
		return errors.New("redirects: admin site and service are required")
	}

	// Track newly created redirects submitted with Active=false between
	// BeforeSave and AfterSave, because GORM omits zero-value bools with a
	// default:true tag on INSERT. Keyed by the per-save *Redirect pointer and
	// cleaned up in AfterSave as well as on context cancellation.
	var inactiveCreates sync.Map

	deleteAction := admin.DeleteSelected[Redirect]()
	baseDeleteRun := deleteAction.Run
	deleteAction.Run = func(r *http.Request, tx *gorm.DB, objects []*Redirect) error {
		paths := make([]string, 0, len(objects))
		for _, obj := range objects {
			paths = append(paths, obj.OldPath)
		}
		if err := baseDeleteRun(r, tx, objects); err != nil {
			return err
		}
		return service.invalidateOnCommit(r.Context(), tx, paths...)
	}

	return admin.Register(site, admin.Config[Redirect]{
		DB:    service.db,
		Slug:  "redirects",
		Title: "Redirects",
		Label: func(r *Redirect) string {
			if r == nil {
				return ""
			}
			if r.StatusCode == http.StatusGone {
				return r.OldPath + " (410)"
			}
			return r.OldPath + " -> " + r.NewPath
		},
		Seed: func(*http.Request) Redirect {
			return Redirect{StatusCode: http.StatusMovedPermanently, Active: true}
		},
		Scope: func(r *http.Request, db *gorm.DB) *gorm.DB {
			// For single-object POST /admin/redirects/{id}/delete, Scope runs
			// inside admin's database.Atomic transaction before tx.Delete; capture
			// the row's OldPath and schedule post-commit cache invalidation.
			if r != nil && r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/delete") {
				if id, err := strconv.ParseInt(r.PathValue("id"), 10, 64); err == nil && id > 0 {
					var existing Redirect
					if err := db.Session(&gorm.Session{NewDB: true}).Select("old_path").First(&existing, id).Error; err == nil && existing.OldPath != "" {
						_ = database.OnCommit(db, func(hookCtx context.Context) error {
							return service.invalidate(hookCtx, []string{existing.OldPath})
						})
					}
				}
			}
			return db
		},
		Fields: []admin.Field{
			{Name: "ID", Label: "ID", ReadOnly: true},
			{Name: "OldPath", Label: "Old path", Required: true},
			{Name: "NewPath", Label: "New path"},
			{Name: "StatusCode", Label: "Status code", Required: true, Widget: "select", Choices: statusChoices()},
			{Name: "Active", Label: "Active"},
			{Name: "CreatedAt", Label: "Created", ReadOnly: true},
			{Name: "UpdatedAt", Label: "Updated", ReadOnly: true},
		},
		Model: model.Config[Redirect]{
			Fields: []model.Field{
				{
					Name:     "OldPath",
					Required: true,
					Check: func(_ context.Context, _ *gorm.DB, value any) error {
						v, _ := value.(string)
						if msg := validateOldPath(v); msg != "" {
							return model.Errors{"OldPath": msg}
						}
						return nil
					},
				},
				{Name: "NewPath"},
				{
					Name:     "StatusCode",
					Required: true,
					Check: func(_ context.Context, _ *gorm.DB, value any) error {
						v, _ := value.(int)
						if !ValidStatusCode(v) {
							return model.Errors{"StatusCode": "Status code must be 301, 302, 307, 308, or 410."}
						}
						return nil
					},
				},
				{Name: "Active"},
			},
			BeforeSave: func(ctx context.Context, tx *gorm.DB, proposed *Redirect) error {
				if errs := service.validateModelErrors(*proposed); len(errs) > 0 {
					return errs
				}
				if proposed.ID == 0 && !proposed.Active {
					stop := context.AfterFunc(ctx, func() { inactiveCreates.Delete(proposed) })
					inactiveCreates.Store(proposed, stop)
				}
				var paths []string
				if proposed.ID > 0 {
					var existing Redirect
					if err := tx.Session(&gorm.Session{NewDB: true}).Select("old_path").First(&existing, proposed.ID).Error; err != nil {
						return err
					}
					if existing.OldPath != "" {
						paths = append(paths, existing.OldPath)
					}
				}
				paths = append(paths, proposed.OldPath)
				return service.invalidateOnCommit(ctx, tx, paths...)
			},
			AfterSave: func(_ context.Context, tx *gorm.DB, saved *Redirect) error {
				if v, ok := inactiveCreates.LoadAndDelete(saved); ok {
					if stop, ok := v.(func() bool); ok {
						stop()
					}
					if saved.Active {
						if err := tx.Session(&gorm.Session{NewDB: true}).Model(saved).Update("active", false).Error; err != nil {
							return err
						}
						saved.Active = false
					}
				}
				return nil
			},
		},
		Search: []string{"OldPath", "NewPath"},
		Filters: []admin.Filter{
			{Name: "Active", Label: "Active"},
			{
				Name:  "StatusCode",
				Label: "Status code",
				Choices: func(*http.Request) ([]forms.Choice, error) {
					return statusChoices(), nil
				},
			},
		},
		Ordering:     []string{"ID", "OldPath", "NewPath", "StatusCode", "Active", "CreatedAt", "UpdatedAt"},
		DefaultOrder: "OldPath",
		Actions:      []admin.BulkAction[Redirect]{deleteAction},
	})
}

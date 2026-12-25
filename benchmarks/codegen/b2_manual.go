package codegenbench

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/flash"
	"github.com/cicadalabsmv/cicadel/pkg/forms"
	"github.com/cicadalabsmv/cicadel/pkg/forms/model"
	"github.com/cicadalabsmv/cicadel/pkg/htmx"
	"github.com/cicadalabsmv/cicadel/pkg/paginate"
	"github.com/cicadalabsmv/cicadel/pkg/response"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"github.com/cicadalabsmv/cicadel/pkg/views"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// NewB2Manual registers tenant-scoped Project and Task routes using Cicadel v0.6.0
// manual views.List/Detail/Create/Update/Delete handlers, database.Atomic actions,
// and .templ views.
func NewB2Manual(cfg B2Config) ([]urls.Route, error) {
	popFlash := func(r *http.Request) []flash.Message {
		msgs, _ := flash.From(r.Context()).Pop(r.Context())
		return msgs
	}
	render := func(w http.ResponseWriter, r *http.Request, status int, c ui.Content) error {
		return (ui.Renderer{}).HTML(r.Context(), w, status, c)
	}
	deny := func(w http.ResponseWriter, r *http.Request) {
		if cfg.LoginURL != "" && cfg.UserID(r) <= 0 {
			_ = response.Redirect(w, r, cfg.LoginURL)
			return
		}
		response.Error(w, http.StatusForbidden)
	}
	authEditor := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if cfg.UserID(r) <= 0 {
				deny(w, r)
				return
			}
			if cfg.Role(r) != "editor" {
				response.Error(w, http.StatusForbidden)
				return
			}
			next(w, r)
		}
	}
	isEditor := func(r *http.Request) bool {
		return cfg.UserID(r) > 0 && cfg.Role(r) == "editor"
	}
	likeEscape := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

	projScope := views.TenantScope[SaasProject](cfg.TenantID)
	taskScope := views.TenantScope[SaasTask](cfg.TenantID)

	// --- Projects (manual v0.6.0 wiring) ---
	projFormCfg := model.Config[SaasProject]{
		VersionField: "Version",
		Fields: []model.Field{
			{Name: "Name", Input: "name", Required: true, MaxRunes: 160},
			{Name: "Code", Input: "code", Required: true, MaxRunes: 40},
		},
	}
	projList, err := views.List[SaasProject](views.ListConfig[SaasProject]{
		DB: cfg.DB,
		Scope: func(r *http.Request, q *gorm.DB) *gorm.DB {
			q = projScope(r, q)
			if s := strings.TrimSpace(r.URL.Query().Get("q")); s != "" {
				pat := "%" + likeEscape.Replace(s) + "%"
				q = q.Where("name ILIKE ? ESCAPE '\\' OR code ILIKE ? ESCAPE '\\'", pat, pat)
			}
			return q
		},
		Authorize:  isEditor,
		OrderBy:    "id DESC",
		Pagination: paginate.Options{PerPage: 10, Param: "page"},
		Render: func(w http.ResponseWriter, r *http.Request, page paginate.Page[SaasProject]) error {
			return render(w, r, http.StatusOK, ui.Fragment(b2PreProjListPage(page, r.URL.Query().Get("q"), popFlash(r))))
		},
	})
	if err != nil {
		return nil, err
	}
	projDetail, err := views.Detail[SaasProject](views.DetailConfig[SaasProject]{
		DB:    cfg.DB,
		Scope: projScope,
		Authorize: func(r *http.Request, p *SaasProject) bool {
			return isEditor(r) && p != nil && p.OwnerID == cfg.UserID(r)
		},
		Render: func(w http.ResponseWriter, r *http.Request, p *SaasProject) error {
			return render(w, r, http.StatusOK, ui.Fragment(b2PreProjDetailPage(p, popFlash(r))))
		},
	})
	if err != nil {
		return nil, err
	}
	projCreate, err := views.Create[SaasProject](views.CreateConfig[SaasProject]{
		DB:        cfg.DB,
		Form:      projFormCfg,
		Authorize: func(r *http.Request, _ *SaasProject) bool { return isEditor(r) },
		Seed: func(r *http.Request) SaasProject {
			return SaasProject{TenantID: cfg.TenantID(r), OwnerID: cfg.UserID(r)}
		},
		SuccessURL:   func(_ *http.Request, p *SaasProject) string { return fmt.Sprintf("/projects/%d", p.ID) },
		FlashSuccess: "Project created.",
		Render: func(w http.ResponseWriter, r *http.Request, status int, st views.FormState[SaasProject]) error {
			return render(w, r, status, ui.Fragment(b2PreProjFormPage("New Project", "/projects/new", "/projects/", st, cfg.CSRFToken(r.Context()), popFlash(r))))
		},
	})
	if err != nil {
		return nil, err
	}
	projUpdate, err := views.Update[SaasProject](views.UpdateConfig[SaasProject]{
		DB:    cfg.DB,
		Scope: projScope,
		Form:  projFormCfg,
		Authorize: func(r *http.Request, p *SaasProject) bool {
			return isEditor(r) && (p == nil || p.OwnerID == cfg.UserID(r))
		},
		SuccessURL:   func(_ *http.Request, p *SaasProject) string { return fmt.Sprintf("/projects/%d", p.ID) },
		FlashSuccess: "Project updated.",
		Render: func(w http.ResponseWriter, r *http.Request, status int, st views.FormState[SaasProject]) error {
			action := fmt.Sprintf("/projects/%d/edit", st.Object.ID)
			cancel := fmt.Sprintf("/projects/%d", st.Object.ID)
			return render(w, r, status, ui.Fragment(b2PreProjFormPage("Edit Project", action, cancel, st, cfg.CSRFToken(r.Context()), popFlash(r))))
		},
	})
	if err != nil {
		return nil, err
	}
	projDeleteConfirm, err := views.Detail[SaasProject](views.DetailConfig[SaasProject]{
		DB:    cfg.DB,
		Scope: projScope,
		Authorize: func(r *http.Request, p *SaasProject) bool {
			return isEditor(r) && p != nil && p.OwnerID == cfg.UserID(r)
		},
		Render: func(w http.ResponseWriter, r *http.Request, p *SaasProject) error {
			return render(w, r, http.StatusOK, ui.Fragment(b2PreProjDeletePage(p, strconv.FormatInt(p.Version, 10), cfg.CSRFToken(r.Context()), popFlash(r))))
		},
	})
	if err != nil {
		return nil, err
	}
	projDelete, err := views.Delete[SaasProject](views.DeleteConfig[SaasProject]{
		DB:           cfg.DB,
		Scope:        projScope,
		VersionField: "Version",
		Authorize: func(r *http.Request, p *SaasProject) bool {
			return isEditor(r) && p != nil && p.OwnerID == cfg.UserID(r)
		},
		SuccessURL:   func(*http.Request, *SaasProject) string { return "/projects/" },
		FlashSuccess: "Project deleted.",
	})
	if err != nil {
		return nil, err
	}

	// --- Tasks (manual v0.6.0 wiring) ---
	loadProjChoices := func(r *http.Request) ([]forms.Choice, map[int64]string, error) {
		var projs []SaasProject
		if err := projScope(r, cfg.DB.WithContext(r.Context()).Model(&SaasProject{})).Order("id ASC").Limit(200).Find(&projs).Error; err != nil {
			return nil, nil, err
		}
		choices := make([]forms.Choice, 0, len(projs))
		labels := make(map[int64]string, len(projs))
		for _, p := range projs {
			choices = append(choices, forms.Choice{Value: strconv.FormatInt(p.ID, 10), Label: p.Name})
			labels[p.ID] = p.Name
		}
		return choices, labels, nil
	}
	type taskReqKey struct{}
	taskFormCfg := model.Config[SaasTask]{
		VersionField: "Version",
		Fields: []model.Field{
			{Name: "Title", Input: "title", Required: true, MaxRunes: 200},
			{Name: "ProjectID", Input: "project_id", Required: true, Check: func(ctx context.Context, tx *gorm.DB, val any) error {
				pid, _ := val.(int64)
				req, _ := ctx.Value(taskReqKey{}).(*http.Request)
				if req == nil || pid <= 0 {
					return model.Errors{"project_id": "Select a valid project."}
				}
				var count int64
				if err := projScope(req, tx.WithContext(ctx).Model(&SaasProject{})).Where("id = ?", pid).Count(&count).Error; err != nil {
					return err
				}
				if count == 0 {
					return model.Errors{"project_id": "Select an available project in this workspace."}
				}
				return nil
			}},
			{Name: "Status", Input: "status"},
			{Name: "Priority", Input: "priority"},
			{Name: "Notes", Input: "notes", MaxRunes: 5000},
		},
	}
	taskList, err := views.List[SaasTask](views.ListConfig[SaasTask]{
		DB: cfg.DB,
		Scope: func(r *http.Request, q *gorm.DB) *gorm.DB {
			q = taskScope(r, q)
			if s := strings.TrimSpace(r.URL.Query().Get("q")); s != "" {
				pat := "%" + likeEscape.Replace(s) + "%"
				q = q.Where("title ILIKE ? ESCAPE '\\' OR notes ILIKE ? ESCAPE '\\'", pat, pat)
			}
			if pid := r.URL.Query().Get("project_id"); pid != "" {
				if id, err := strconv.ParseInt(pid, 10, 64); err == nil {
					q = q.Where("project_id = ?", id)
				}
			}
			if st := r.URL.Query().Get("status"); st != "" {
				q = q.Where("status = ?", st)
			}
			return q
		},
		Authorize:  isEditor,
		OrderBy:    "id DESC",
		Pagination: paginate.Options{PerPage: 10, Param: "page"},
		Render: func(w http.ResponseWriter, r *http.Request, page paginate.Page[SaasTask]) error {
			choices, labels, err := loadProjChoices(r)
			if err != nil {
				return err
			}
			w.Header().Add("Vary", "HX-Request")
			if htmx.IsPartial(r) {
				return render(w, r, http.StatusOK, ui.Fragment(b2PreTaskResults(page, labels)))
			}
			q := r.URL.Query()
			return render(w, r, http.StatusOK, ui.Fragment(b2PreTaskListPage(page, labels, choices, q.Get("q"), q.Get("project_id"), q.Get("status"), popFlash(r))))
		},
	})
	if err != nil {
		return nil, err
	}
	taskDetail, err := views.Detail[SaasTask](views.DetailConfig[SaasTask]{
		DB:        cfg.DB,
		Scope:     taskScope,
		Authorize: func(r *http.Request, t *SaasTask) bool { return isEditor(r) && t != nil && t.OwnerID == cfg.UserID(r) },
		Render: func(w http.ResponseWriter, r *http.Request, t *SaasTask) error {
			var proj SaasProject
			projLabel := ""
			if err := projScope(r, cfg.DB.WithContext(r.Context()).Model(&SaasProject{})).Where("id = ?", t.ProjectID).First(&proj).Error; err == nil {
				projLabel = proj.Name
			}
			return render(w, r, http.StatusOK, ui.Fragment(b2PreTaskDetailPage(t, projLabel, cfg.CSRFToken(r.Context()), popFlash(r))))
		},
	})
	if err != nil {
		return nil, err
	}
	taskCreate, err := views.Create[SaasTask](views.CreateConfig[SaasTask]{
		DB:        cfg.DB,
		Form:      taskFormCfg,
		Authorize: func(r *http.Request, _ *SaasTask) bool { return isEditor(r) },
		Seed: func(r *http.Request) SaasTask {
			return SaasTask{TenantID: cfg.TenantID(r), OwnerID: cfg.UserID(r), Status: "open", Priority: "normal"}
		},
		SuccessURL:   func(_ *http.Request, t *SaasTask) string { return fmt.Sprintf("/tasks/%d", t.ID) },
		FlashSuccess: "Task created.",
		Render: func(w http.ResponseWriter, r *http.Request, status int, st views.FormState[SaasTask]) error {
			choices, _, err := loadProjChoices(r)
			if err != nil {
				return err
			}
			return render(w, r, status, ui.Fragment(b2PreTaskFormPage("New Task", "/tasks/new", "/tasks/", st, choices, cfg.CSRFToken(r.Context()), popFlash(r))))
		},
	})
	if err != nil {
		return nil, err
	}
	taskUpdate, err := views.Update[SaasTask](views.UpdateConfig[SaasTask]{
		DB:    cfg.DB,
		Scope: taskScope,
		Form:  taskFormCfg,
		Authorize: func(r *http.Request, t *SaasTask) bool {
			return isEditor(r) && (t == nil || t.OwnerID == cfg.UserID(r))
		},
		SuccessURL:   func(_ *http.Request, t *SaasTask) string { return fmt.Sprintf("/tasks/%d", t.ID) },
		FlashSuccess: "Task updated.",
		Render: func(w http.ResponseWriter, r *http.Request, status int, st views.FormState[SaasTask]) error {
			choices, _, err := loadProjChoices(r)
			if err != nil {
				return err
			}
			action := fmt.Sprintf("/tasks/%d/edit", st.Object.ID)
			cancel := fmt.Sprintf("/tasks/%d", st.Object.ID)
			return render(w, r, status, ui.Fragment(b2PreTaskFormPage("Edit Task", action, cancel, st, choices, cfg.CSRFToken(r.Context()), popFlash(r))))
		},
	})
	if err != nil {
		return nil, err
	}
	taskDeleteConfirm, err := views.Detail[SaasTask](views.DetailConfig[SaasTask]{
		DB:        cfg.DB,
		Scope:     taskScope,
		Authorize: func(r *http.Request, t *SaasTask) bool { return isEditor(r) && t != nil && t.OwnerID == cfg.UserID(r) },
		Render: func(w http.ResponseWriter, r *http.Request, t *SaasTask) error {
			return render(w, r, http.StatusOK, ui.Fragment(b2PreTaskDeletePage(t, strconv.FormatInt(t.Version, 10), cfg.CSRFToken(r.Context()), popFlash(r))))
		},
	})
	if err != nil {
		return nil, err
	}
	taskDelete, err := views.Delete[SaasTask](views.DeleteConfig[SaasTask]{
		DB:           cfg.DB,
		Scope:        taskScope,
		VersionField: "Version",
		Authorize:    func(r *http.Request, t *SaasTask) bool { return isEditor(r) && t != nil && t.OwnerID == cfg.UserID(r) },
		SuccessURL:   func(*http.Request, *SaasTask) string { return "/tasks/" },
		FlashSuccess: "Task deleted.",
	})
	if err != nil {
		return nil, err
	}
	taskComplete := func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			response.Error(w, http.StatusMethodNotAllowed)
			return
		}
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil || id <= 0 {
			response.Error(w, http.StatusNotFound)
			return
		}
		if _, err := forms.Parse(r); err != nil {
			response.Error(w, http.StatusBadRequest)
			return
		}
		errDenied := errors.New("denied")
		err = database.Atomic(r.Context(), cfg.DB, func(tx *gorm.DB) error {
			var locked SaasTask
			if err := taskScope(r, tx.Model(&SaasTask{})).Clauses(clause.Locking{Strength: "UPDATE"}).First(&locked, id).Error; err != nil {
				return err
			}
			if locked.OwnerID != cfg.UserID(r) {
				return errDenied
			}
			locked.Status = "done"
			return tx.Save(&locked).Error
		})
		if err != nil {
			switch {
			case errors.Is(err, errDenied):
				response.Error(w, http.StatusForbidden)
			case errors.Is(err, gorm.ErrRecordNotFound):
				response.Error(w, http.StatusNotFound)
			default:
				response.Error(w, http.StatusInternalServerError)
			}
			return
		}
		_ = flash.From(r.Context()).Success(r.Context(), "Task completed.")
		target := fmt.Sprintf("/tasks/%d", id)
		if htmx.IsRequest(r) {
			_ = htmx.Redirect(w, target)
			return
		}
		_ = response.Redirect(w, r, target)
	}

	withReqCtx := func(next http.HandlerFunc) http.HandlerFunc {
		return authEditor(func(w http.ResponseWriter, r *http.Request) {
			next(w, r.WithContext(context.WithValue(r.Context(), taskReqKey{}, r)))
		})
	}

	return []urls.Route{
		urls.Path(http.MethodGet, "/projects/", "saas_projects:list", authEditor(projList)),
		urls.Path(http.MethodGet, "/projects/new", "saas_projects:new", authEditor(projCreate)),
		urls.Path(http.MethodPost, "/projects/new", "saas_projects:create", authEditor(projCreate)),
		urls.Path(http.MethodGet, "/projects/{id}", "saas_projects:detail", authEditor(projDetail)),
		urls.Path(http.MethodGet, "/projects/{id}/edit", "saas_projects:edit", authEditor(projUpdate)),
		urls.Path(http.MethodPost, "/projects/{id}/edit", "saas_projects:update", authEditor(projUpdate)),
		urls.Path(http.MethodGet, "/projects/{id}/delete", "saas_projects:delete_confirm", authEditor(projDeleteConfirm)),
		urls.Path(http.MethodPost, "/projects/{id}/delete", "saas_projects:delete", authEditor(projDelete)),

		urls.Path(http.MethodGet, "/tasks/", "saas_tasks:list", authEditor(taskList)),
		urls.Path(http.MethodGet, "/tasks/new", "saas_tasks:new", withReqCtx(taskCreate)),
		urls.Path(http.MethodPost, "/tasks/new", "saas_tasks:create", withReqCtx(taskCreate)),
		urls.Path(http.MethodGet, "/tasks/{id}", "saas_tasks:detail", authEditor(taskDetail)),
		urls.Path(http.MethodGet, "/tasks/{id}/edit", "saas_tasks:edit", withReqCtx(taskUpdate)),
		urls.Path(http.MethodPost, "/tasks/{id}/edit", "saas_tasks:update", withReqCtx(taskUpdate)),
		urls.Path(http.MethodGet, "/tasks/{id}/delete", "saas_tasks:delete_confirm", authEditor(taskDeleteConfirm)),
		urls.Path(http.MethodPost, "/tasks/{id}/delete", "saas_tasks:delete", authEditor(taskDelete)),
		urls.Path(http.MethodPost, "/tasks/{id}/complete", "saas_tasks:action:complete", authEditor(taskComplete)),
	}, nil
}

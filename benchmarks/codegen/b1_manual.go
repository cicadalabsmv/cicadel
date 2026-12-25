package codegenbench

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/cicadalabsmv/cicadel/pkg/flash"
	"github.com/cicadalabsmv/cicadel/pkg/forms"
	"github.com/cicadalabsmv/cicadel/pkg/forms/model"
	"github.com/cicadalabsmv/cicadel/pkg/paginate"
	"github.com/cicadalabsmv/cicadel/pkg/response"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"github.com/cicadalabsmv/cicadel/pkg/views"
	"gorm.io/gorm"
)

// NewB1Manual registers Category and Post routes using Cicadel v0.6.0 manual
// views.List/Detail/Create/Update/Delete handlers and .templ views.
func NewB1Manual(cfg B1Config) ([]urls.Route, error) {
	allRows := func(_ *http.Request, q *gorm.DB) *gorm.DB { return q }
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
	likeEscape := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

	// --- Categories (manual v0.6.0 wiring) ---
	catFormCfg := model.Config[BlogCategory]{
		VersionField: "Version",
		Fields: []model.Field{
			{Name: "Name", Input: "name", Required: true, MaxRunes: 120},
			{Name: "Slug", Input: "slug", Required: true, MaxRunes: 120},
		},
	}
	catList, err := views.List[BlogCategory](views.ListConfig[BlogCategory]{
		DB: cfg.DB,
		Scope: func(r *http.Request, q *gorm.DB) *gorm.DB {
			if s := strings.TrimSpace(r.URL.Query().Get("q")); s != "" {
				pat := "%" + likeEscape.Replace(s) + "%"
				q = q.Where("name ILIKE ? ESCAPE '\\' OR slug ILIKE ? ESCAPE '\\'", pat, pat)
			}
			return q
		},
		Authorize:  func(*http.Request) bool { return true },
		OrderBy:    "id DESC",
		Pagination: paginate.Options{PerPage: 10, Param: "page"},
		Render: func(w http.ResponseWriter, r *http.Request, page paginate.Page[BlogCategory]) error {
			return render(w, r, http.StatusOK, ui.Fragment(b1PreCatListPage(page, cfg.UserID(r) > 0, r.URL.Query().Get("q"), popFlash(r))))
		},
	})
	if err != nil {
		return nil, err
	}
	catDetail, err := views.Detail[BlogCategory](views.DetailConfig[BlogCategory]{
		DB:        cfg.DB,
		Scope:     allRows,
		Authorize: func(*http.Request, *BlogCategory) bool { return true },
		Render: func(w http.ResponseWriter, r *http.Request, c *BlogCategory) error {
			return render(w, r, http.StatusOK, ui.Fragment(b1PreCatDetailPage(c, cfg.UserID(r) > 0, popFlash(r))))
		},
	})
	if err != nil {
		return nil, err
	}
	catCreate, err := views.Create[BlogCategory](views.CreateConfig[BlogCategory]{
		DB:           cfg.DB,
		Form:         catFormCfg,
		Authorize:    func(r *http.Request, _ *BlogCategory) bool { return cfg.UserID(r) > 0 },
		SuccessURL:   func(_ *http.Request, c *BlogCategory) string { return fmt.Sprintf("/categories/%d", c.ID) },
		FlashSuccess: "Category created.",
		Render: func(w http.ResponseWriter, r *http.Request, status int, st views.FormState[BlogCategory]) error {
			return render(w, r, status, ui.Fragment(b1PreCatFormPage("New Category", "/categories/new", "/categories/", st, cfg.CSRFToken(r.Context()), popFlash(r))))
		},
	})
	if err != nil {
		return nil, err
	}
	catUpdate, err := views.Update[BlogCategory](views.UpdateConfig[BlogCategory]{
		DB:           cfg.DB,
		Scope:        allRows,
		Form:         catFormCfg,
		Authorize:    func(r *http.Request, _ *BlogCategory) bool { return cfg.UserID(r) > 0 },
		SuccessURL:   func(_ *http.Request, c *BlogCategory) string { return fmt.Sprintf("/categories/%d", c.ID) },
		FlashSuccess: "Category updated.",
		Render: func(w http.ResponseWriter, r *http.Request, status int, st views.FormState[BlogCategory]) error {
			action := fmt.Sprintf("/categories/%d/edit", st.Object.ID)
			cancel := fmt.Sprintf("/categories/%d", st.Object.ID)
			return render(w, r, status, ui.Fragment(b1PreCatFormPage("Edit Category", action, cancel, st, cfg.CSRFToken(r.Context()), popFlash(r))))
		},
	})
	if err != nil {
		return nil, err
	}
	catDeleteConfirm, err := views.Detail[BlogCategory](views.DetailConfig[BlogCategory]{
		DB:        cfg.DB,
		Scope:     allRows,
		Authorize: func(r *http.Request, _ *BlogCategory) bool { return cfg.UserID(r) > 0 },
		Render: func(w http.ResponseWriter, r *http.Request, c *BlogCategory) error {
			return render(w, r, http.StatusOK, ui.Fragment(b1PreCatDeletePage(c, strconv.FormatInt(c.Version, 10), cfg.CSRFToken(r.Context()), popFlash(r))))
		},
	})
	if err != nil {
		return nil, err
	}
	catDelete, err := views.Delete[BlogCategory](views.DeleteConfig[BlogCategory]{
		DB:           cfg.DB,
		Scope:        allRows,
		VersionField: "Version",
		Authorize:    func(r *http.Request, _ *BlogCategory) bool { return cfg.UserID(r) > 0 },
		SuccessURL:   func(*http.Request, *BlogCategory) string { return "/categories/" },
		FlashSuccess: "Category deleted.",
	})
	if err != nil {
		return nil, err
	}

	// --- Posts (manual v0.6.0 wiring) ---
	loadCatChoices := func(ctx context.Context) ([]forms.Choice, error) {
		var cats []BlogCategory
		if err := cfg.DB.WithContext(ctx).Order("id ASC").Limit(200).Find(&cats).Error; err != nil {
			return nil, err
		}
		choices := make([]forms.Choice, 0, len(cats))
		for _, c := range cats {
			choices = append(choices, forms.Choice{Value: strconv.FormatInt(c.ID, 10), Label: c.Name})
		}
		return choices, nil
	}
	postFormCfg := model.Config[BlogPost]{
		VersionField: "Version",
		Fields: []model.Field{
			{Name: "Title", Input: "title", Required: true, MaxRunes: 200},
			{Name: "Slug", Input: "slug", Required: true, MaxRunes: 200},
			{Name: "CategoryID", Input: "category_id", Check: func(ctx context.Context, tx *gorm.DB, val any) error {
				idPtr, _ := val.(*int64)
				if idPtr == nil {
					return nil
				}
				var count int64
				if err := tx.WithContext(ctx).Model(&BlogCategory{}).Where("id = ?", *idPtr).Count(&count).Error; err != nil {
					return err
				}
				if count == 0 {
					return model.Errors{"category_id": "Select a valid category."}
				}
				return nil
			}},
			{Name: "Body", Input: "body", Required: true, MaxRunes: 20000},
			{Name: "Published", Input: "published"},
		},
	}
	postList, err := views.List[BlogPost](views.ListConfig[BlogPost]{
		DB: cfg.DB,
		Scope: func(r *http.Request, q *gorm.DB) *gorm.DB {
			if s := strings.TrimSpace(r.URL.Query().Get("q")); s != "" {
				pat := "%" + likeEscape.Replace(s) + "%"
				q = q.Where("title ILIKE ? ESCAPE '\\' OR slug ILIKE ? ESCAPE '\\' OR body ILIKE ? ESCAPE '\\'", pat, pat, pat)
			}
			if cid := r.URL.Query().Get("category_id"); cid != "" {
				if id, err := strconv.ParseInt(cid, 10, 64); err == nil {
					q = q.Where("category_id = ?", id)
				}
			}
			if pub := r.URL.Query().Get("published"); pub == "true" || pub == "false" {
				q = q.Where("published = ?", pub == "true")
			}
			switch r.URL.Query().Get("o") {
			case "title":
				q = q.Order("title ASC, id ASC")
			case "-title":
				q = q.Order("title DESC, id ASC")
			case "id":
				q = q.Order("id ASC")
			default:
				q = q.Order("id DESC")
			}
			return q
		},
		Authorize:  func(*http.Request) bool { return true },
		Pagination: paginate.Options{PerPage: 10, Param: "page"},
		Render: func(w http.ResponseWriter, r *http.Request, page paginate.Page[BlogPost]) error {
			catChoices, err := loadCatChoices(r.Context())
			if err != nil {
				return err
			}
			catLabels := make(map[int64]string, len(catChoices))
			for _, ch := range catChoices {
				if id, err := strconv.ParseInt(ch.Value, 10, 64); err == nil {
					catLabels[id] = ch.Label
				}
			}
			q := r.URL.Query()
			return render(w, r, http.StatusOK, ui.Fragment(b1PrePostListPage(
				page, catLabels, catChoices, q.Get("q"), q.Get("category_id"), q.Get("published"), q.Get("o"),
				cfg.UserID(r) > 0, cfg.UserID(r), popFlash(r),
			)))
		},
	})
	if err != nil {
		return nil, err
	}
	postDetail, err := views.Detail[BlogPost](views.DetailConfig[BlogPost]{
		DB:        cfg.DB,
		Scope:     allRows,
		Authorize: func(*http.Request, *BlogPost) bool { return true },
		Render: func(w http.ResponseWriter, r *http.Request, p *BlogPost) error {
			catLabel := ""
			if p.CategoryID != nil {
				var cat BlogCategory
				if err := cfg.DB.WithContext(r.Context()).First(&cat, *p.CategoryID).Error; err == nil {
					catLabel = cat.Name
				}
			}
			uid := cfg.UserID(r)
			return render(w, r, http.StatusOK, ui.Fragment(b1PrePostDetailPage(p, catLabel, uid > 0 && p.AuthorID == uid, popFlash(r))))
		},
	})
	if err != nil {
		return nil, err
	}
	postCreate, err := views.Create[BlogPost](views.CreateConfig[BlogPost]{
		DB:           cfg.DB,
		Form:         postFormCfg,
		Authorize:    func(r *http.Request, _ *BlogPost) bool { return cfg.UserID(r) > 0 },
		Seed:         func(r *http.Request) BlogPost { return BlogPost{AuthorID: cfg.UserID(r)} },
		SuccessURL:   func(_ *http.Request, p *BlogPost) string { return fmt.Sprintf("/posts/%d", p.ID) },
		FlashSuccess: "Post created.",
		Render: func(w http.ResponseWriter, r *http.Request, status int, st views.FormState[BlogPost]) error {
			choices, err := loadCatChoices(r.Context())
			if err != nil {
				return err
			}
			return render(w, r, status, ui.Fragment(b1PrePostFormPage("New Post", "/posts/new", "/posts/", st, choices, cfg.CSRFToken(r.Context()), popFlash(r))))
		},
	})
	if err != nil {
		return nil, err
	}
	postUpdate, err := views.Update[BlogPost](views.UpdateConfig[BlogPost]{
		DB:    cfg.DB,
		Scope: allRows,
		Form:  postFormCfg,
		Authorize: func(r *http.Request, p *BlogPost) bool {
			uid := cfg.UserID(r)
			return uid > 0 && (p == nil || p.AuthorID == uid)
		},
		SuccessURL:   func(_ *http.Request, p *BlogPost) string { return fmt.Sprintf("/posts/%d", p.ID) },
		FlashSuccess: "Post updated.",
		Render: func(w http.ResponseWriter, r *http.Request, status int, st views.FormState[BlogPost]) error {
			choices, err := loadCatChoices(r.Context())
			if err != nil {
				return err
			}
			action := fmt.Sprintf("/posts/%d/edit", st.Object.ID)
			cancel := fmt.Sprintf("/posts/%d", st.Object.ID)
			return render(w, r, status, ui.Fragment(b1PrePostFormPage("Edit Post", action, cancel, st, choices, cfg.CSRFToken(r.Context()), popFlash(r))))
		},
	})
	if err != nil {
		return nil, err
	}
	postDeleteConfirm, err := views.Detail[BlogPost](views.DetailConfig[BlogPost]{
		DB:    cfg.DB,
		Scope: allRows,
		Authorize: func(r *http.Request, p *BlogPost) bool {
			uid := cfg.UserID(r)
			return uid > 0 && p != nil && p.AuthorID == uid
		},
		Render: func(w http.ResponseWriter, r *http.Request, p *BlogPost) error {
			return render(w, r, http.StatusOK, ui.Fragment(b1PrePostDeletePage(p, strconv.FormatInt(p.Version, 10), cfg.CSRFToken(r.Context()), popFlash(r))))
		},
	})
	if err != nil {
		return nil, err
	}
	postDelete, err := views.Delete[BlogPost](views.DeleteConfig[BlogPost]{
		DB:           cfg.DB,
		Scope:        allRows,
		VersionField: "Version",
		Authorize: func(r *http.Request, p *BlogPost) bool {
			uid := cfg.UserID(r)
			return uid > 0 && p != nil && p.AuthorID == uid
		},
		SuccessURL:   func(*http.Request, *BlogPost) string { return "/posts/" },
		FlashSuccess: "Post deleted.",
	})
	if err != nil {
		return nil, err
	}

	authGuard := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if cfg.UserID(r) <= 0 {
				deny(w, r)
				return
			}
			next(w, r)
		}
	}

	return []urls.Route{
		urls.Path(http.MethodGet, "/categories/", "blog_categories:list", catList),
		urls.Path(http.MethodGet, "/categories/new", "blog_categories:new", authGuard(catCreate)),
		urls.Path(http.MethodPost, "/categories/new", "blog_categories:create", authGuard(catCreate)),
		urls.Path(http.MethodGet, "/categories/{id}", "blog_categories:detail", catDetail),
		urls.Path(http.MethodGet, "/categories/{id}/edit", "blog_categories:edit", authGuard(catUpdate)),
		urls.Path(http.MethodPost, "/categories/{id}/edit", "blog_categories:update", authGuard(catUpdate)),
		urls.Path(http.MethodGet, "/categories/{id}/delete", "blog_categories:delete_confirm", authGuard(catDeleteConfirm)),
		urls.Path(http.MethodPost, "/categories/{id}/delete", "blog_categories:delete", authGuard(catDelete)),

		urls.Path(http.MethodGet, "/posts/", "blog_posts:list", postList),
		urls.Path(http.MethodGet, "/posts/new", "blog_posts:new", authGuard(postCreate)),
		urls.Path(http.MethodPost, "/posts/new", "blog_posts:create", authGuard(postCreate)),
		urls.Path(http.MethodGet, "/posts/{id}", "blog_posts:detail", postDetail),
		urls.Path(http.MethodGet, "/posts/{id}/edit", "blog_posts:edit", authGuard(postUpdate)),
		urls.Path(http.MethodPost, "/posts/{id}/edit", "blog_posts:update", authGuard(postUpdate)),
		urls.Path(http.MethodGet, "/posts/{id}/delete", "blog_posts:delete_confirm", authGuard(postDeleteConfirm)),
		urls.Path(http.MethodPost, "/posts/{id}/delete", "blog_posts:delete", authGuard(postDelete)),
	}, nil
}

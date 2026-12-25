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
	"github.com/cicadalabsmv/cicadel/pkg/paginate"
	"github.com/cicadalabsmv/cicadel/pkg/response"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"github.com/cicadalabsmv/cicadel/pkg/views"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// B3Config configures the Catalog Portal manual baseline routes.
type B3Config struct {
	DB        *gorm.DB
	CSRFToken func(context.Context) string
	CanManage func(*http.Request) bool
	IsAuth    func(*http.Request) bool
	LoginURL  string
}

// NewB3Manual registers manual v0.6.0 Product CRUD + publish action routes.
func NewB3Manual(cfg B3Config) ([]urls.Route, error) {
	allRows := func(_ *http.Request, q *gorm.DB) *gorm.DB { return q }
	popFlash := func(r *http.Request) []flash.Message {
		msgs, _ := flash.From(r.Context()).Pop(r.Context())
		return msgs
	}
	render := func(w http.ResponseWriter, r *http.Request, status int, c ui.Content) error {
		return (ui.Renderer{}).HTML(r.Context(), w, status, c)
	}
	guard := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if cfg.IsAuth != nil && !cfg.IsAuth(r) {
				if cfg.LoginURL != "" {
					_ = response.Redirect(w, r, cfg.LoginURL)
					return
				}
				response.Error(w, http.StatusUnauthorized)
				return
			}
			if cfg.CanManage != nil && !cfg.CanManage(r) {
				response.Error(w, http.StatusForbidden)
				return
			}
			next(w, r)
		}
	}
	likeEscape := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

	formCfg := model.Config[Product]{
		VersionField: "Version",
		Fields: []model.Field{
			{Name: "Name", Input: "name", Required: true, MaxRunes: 200},
			{Name: "SKU", Input: "sku", Required: true, MaxRunes: 64},
			{Name: "PriceCents", Input: "price_cents", Required: true},
			{Name: "Description", Input: "description"},
			{Name: "Published", Input: "published"},
		},
	}

	listHandler, err := views.List[Product](views.ListConfig[Product]{
		DB: cfg.DB,
		Scope: func(r *http.Request, q *gorm.DB) *gorm.DB {
			if s := strings.TrimSpace(r.URL.Query().Get("q")); s != "" {
				pat := "%" + likeEscape.Replace(s) + "%"
				q = q.Where("name ILIKE ? ESCAPE '\\' OR sku ILIKE ? ESCAPE '\\'", pat, pat)
			}
			return q
		},
		Authorize:  func(r *http.Request) bool { return cfg.CanManage == nil || cfg.CanManage(r) },
		OrderBy:    "id DESC",
		Pagination: paginate.Options{PerPage: 20, Param: "page"},
		Render: func(w http.ResponseWriter, r *http.Request, page paginate.Page[Product]) error {
			return render(w, r, http.StatusOK, ui.Fragment(b3PreProdListPage(page, r.URL.Query().Get("q"), popFlash(r))))
		},
	})
	if err != nil {
		return nil, err
	}

	detailHandler, err := views.Detail[Product](views.DetailConfig[Product]{
		DB:        cfg.DB,
		Scope:     allRows,
		Authorize: func(r *http.Request, _ *Product) bool { return cfg.CanManage == nil || cfg.CanManage(r) },
		Render: func(w http.ResponseWriter, r *http.Request, p *Product) error {
			return render(w, r, http.StatusOK, ui.Fragment(b3PreProdDetailPage(p, cfg.CSRFToken(r.Context()), popFlash(r))))
		},
	})
	if err != nil {
		return nil, err
	}

	createHandler, err := views.Create[Product](views.CreateConfig[Product]{
		DB:           cfg.DB,
		Form:         formCfg,
		Authorize:    func(r *http.Request, _ *Product) bool { return cfg.CanManage == nil || cfg.CanManage(r) },
		SuccessURL:   func(_ *http.Request, p *Product) string { return fmt.Sprintf("/products/%d", p.ID) },
		FlashSuccess: "Product created.",
		Render: func(w http.ResponseWriter, r *http.Request, status int, st views.FormState[Product]) error {
			return render(w, r, status, ui.Fragment(b3PreProdFormPage("New Product", "/products/new", "/products/", st, cfg.CSRFToken(r.Context()), popFlash(r))))
		},
	})
	if err != nil {
		return nil, err
	}

	updateHandler, err := views.Update[Product](views.UpdateConfig[Product]{
		DB:           cfg.DB,
		Scope:        allRows,
		Form:         formCfg,
		Authorize:    func(r *http.Request, _ *Product) bool { return cfg.CanManage == nil || cfg.CanManage(r) },
		SuccessURL:   func(_ *http.Request, p *Product) string { return fmt.Sprintf("/products/%d", p.ID) },
		FlashSuccess: "Product updated.",
		Render: func(w http.ResponseWriter, r *http.Request, status int, st views.FormState[Product]) error {
			action := fmt.Sprintf("/products/%d/edit", st.Object.ID)
			cancel := fmt.Sprintf("/products/%d", st.Object.ID)
			return render(w, r, status, ui.Fragment(b3PreProdFormPage("Edit Product", action, cancel, st, cfg.CSRFToken(r.Context()), popFlash(r))))
		},
	})
	if err != nil {
		return nil, err
	}

	deleteConfirmHandler, err := views.Detail[Product](views.DetailConfig[Product]{
		DB:        cfg.DB,
		Scope:     allRows,
		Authorize: func(r *http.Request, _ *Product) bool { return cfg.CanManage == nil || cfg.CanManage(r) },
		Render: func(w http.ResponseWriter, r *http.Request, p *Product) error {
			return render(w, r, http.StatusOK, ui.Fragment(b3PreProdDeletePage(p, strconv.FormatInt(p.Version, 10), cfg.CSRFToken(r.Context()), popFlash(r))))
		},
	})
	if err != nil {
		return nil, err
	}

	deleteHandler, err := views.Delete[Product](views.DeleteConfig[Product]{
		DB:           cfg.DB,
		Scope:        allRows,
		VersionField: "Version",
		Authorize:    func(r *http.Request, _ *Product) bool { return cfg.CanManage == nil || cfg.CanManage(r) },
		SuccessURL:   func(*http.Request, *Product) string { return "/products/" },
		FlashSuccess: "Product deleted.",
	})
	if err != nil {
		return nil, err
	}

	publishHandler := func(w http.ResponseWriter, r *http.Request) {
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
		err = database.Atomic(r.Context(), cfg.DB, func(tx *gorm.DB) error {
			var locked Product
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&locked, id).Error; err != nil {
				return err
			}
			locked.Published = true
			return tx.Save(&locked).Error
		})
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				response.Error(w, http.StatusNotFound)
				return
			}
			response.Error(w, http.StatusInternalServerError)
			return
		}
		_ = flash.From(r.Context()).Success(r.Context(), "Publish completed.")
		_ = response.Redirect(w, r, fmt.Sprintf("/products/%d", id))
	}

	return []urls.Route{
		urls.Path(http.MethodGet, "/products/", "catalog_product:list", guard(listHandler)),
		urls.Path(http.MethodGet, "/products/new", "catalog_product:new", guard(createHandler)),
		urls.Path(http.MethodPost, "/products/new", "catalog_product:create", guard(createHandler)),
		urls.Path(http.MethodGet, "/products/{id}", "catalog_product:detail", guard(detailHandler)),
		urls.Path(http.MethodGet, "/products/{id}/edit", "catalog_product:edit", guard(updateHandler)),
		urls.Path(http.MethodPost, "/products/{id}/edit", "catalog_product:update", guard(updateHandler)),
		urls.Path(http.MethodGet, "/products/{id}/delete", "catalog_product:delete_confirm", guard(deleteConfirmHandler)),
		urls.Path(http.MethodPost, "/products/{id}/delete", "catalog_product:delete", guard(deleteHandler)),
		urls.Path(http.MethodPost, "/products/{id}/publish", "catalog_product:action_publish", guard(publishHandler)),
	}, nil
}

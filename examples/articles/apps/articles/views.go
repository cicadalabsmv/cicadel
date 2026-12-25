package articles

import (
	"errors"
	"github.com/a-h/templ"
	"github.com/cicadalabsmv/cicadel/pkg/forms"
	"github.com/cicadalabsmv/cicadel/pkg/response"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
	"gorm.io/gorm"
	"net/http"
	"strconv"
)

func (v *Views) render(w http.ResponseWriter, r *http.Request, status int, content templ.Component) {
	if err := (ui.Renderer{}).HTML(r.Context(), w, status, ui.Fragment(content)); err != nil && !ui.Committed(err) {
		response.Error(w, 500)
	}
}
func (v *Views) List(w http.ResponseWriter, r *http.Request) {
	var rows []Article
	if e := v.DB.WithContext(r.Context()).Preload("Author").Order("id DESC").Limit(100).Find(&rows).Error; e != nil {
		response.Error(w, 500)
		return
	}
	v.render(w, r, 200, listPage(rows, v.Sessions.UserID(r.Context()), v.Sessions.CSRFToken(r.Context())))
}
func (v *Views) load(w http.ResponseWriter, r *http.Request) (Article, bool) {
	id, e := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if e != nil || id <= 0 {
		response.Error(w, 404)
		return Article{}, false
	}
	var a Article
	e = v.DB.WithContext(r.Context()).Preload("Author").First(&a, id).Error
	if e != nil {
		if errors.Is(e, gorm.ErrRecordNotFound) {
			response.Error(w, 404)
		} else {
			response.Error(w, 500)
		}
		return a, false
	}
	return a, true
}
func (v *Views) Detail(w http.ResponseWriter, r *http.Request) {
	a, ok := v.load(w, r)
	if !ok {
		return
	}
	v.render(w, r, 200, detailPage(a, v.Sessions.UserID(r.Context())))
}
func (v *Views) API(w http.ResponseWriter, r *http.Request) {
	var rows []struct {
		ID    int64  `json:"id"`
		Title string `json:"title"`
	}
	if e := v.DB.WithContext(r.Context()).Model(&Article{}).Select("id,title").Order("id DESC").Limit(100).Scan(&rows).Error; e != nil {
		response.Error(w, 500)
		return
	}
	if rows == nil {
		rows = []struct {
			ID    int64  `json:"id"`
			Title string `json:"title"`
		}{}
	}
	if e := response.JSON(w, 200, rows); e != nil {
		response.Error(w, 500)
	}
}

// A valid dummy hash gives unknown users the same password-hash work as known users.
const dummyHash = "$2a$10$7EqJtq98hPqEX7fNZaFWoO5kN3MaXwIKK3K9G3jQF.4M5j3fqYj5C"

func (v *Views) Login(w http.ResponseWriter, r *http.Request) {
	message := ""
	status := 200
	if r.Method == "POST" {
		f, e := forms.Parse(r)
		if e != nil {
			response.Error(w, 400)
			return
		}
		var user User
		e = v.DB.WithContext(r.Context()).Where("username = ?", f.Values.Get("username")).First(&user).Error
		if e != nil && !errors.Is(e, gorm.ErrRecordNotFound) {
			response.Error(w, 500)
			return
		}
		hash := user.PasswordHash
		if e != nil {
			hash = dummyHash
		}
		valid := security.CheckPassword(hash, f.Values.Get("password"))
		if e == nil && valid {
			if e = v.Sessions.Login(r.Context(), user.ID); e != nil {
				response.Error(w, 500)
				return
			}
			_ = response.Redirect(w, r, "/")
			return
		}
		message = "Invalid username or password."
		status = 422
	}
	v.render(w, r, status, loginPage(message, v.Sessions.CSRFToken(r.Context())))
}
func (v *Views) Logout(w http.ResponseWriter, r *http.Request) {
	if e := v.Sessions.Logout(r.Context()); e != nil {
		response.Error(w, 500)
		return
	}
	_ = response.Redirect(w, r, "/")
}
func (v *Views) Edit(w http.ResponseWriter, r *http.Request) {
	uid := v.Sessions.UserID(r.Context())
	if uid == 0 {
		response.Error(w, 401)
		return
	}
	a := Article{AuthorID: uid}
	if r.PathValue("id") != "" {
		var ok bool
		a, ok = v.load(w, r)
		if !ok {
			return
		}
		if a.AuthorID != uid {
			response.Error(w, 403)
			return
		}
	}
	var fieldErrors map[string]string
	status := 200
	if r.Method == "POST" {
		f, e := forms.Parse(r)
		if e != nil {
			response.Error(w, 400)
			return
		}
		a.Title = f.Required("title", 200)
		a.Body = f.Required("body", 20000)
		fieldErrors = f.Errors
		if f.Valid() {
			e = v.DB.WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
				if a.ID == 0 {
					return tx.Omit("Author").Create(&a).Error
				}
				result := tx.Model(&Article{}).Where("id = ? AND author_id = ?", a.ID, uid).Updates(map[string]any{"title": a.Title, "body": a.Body})
				if result.Error != nil {
					return result.Error
				}
				if result.RowsAffected != 1 {
					return gorm.ErrRecordNotFound
				}
				return nil
			})
			if e != nil {
				response.Error(w, 500)
				return
			}
			_ = response.Redirect(w, r, "/articles/"+strconv.FormatInt(a.ID, 10))
			return
		}
		status = 422
	}
	v.render(w, r, status, editPage(a, fieldErrors, v.Sessions.CSRFToken(r.Context())))
}

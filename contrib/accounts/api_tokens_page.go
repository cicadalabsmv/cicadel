package accounts

import (
	"github.com/cicadalabsmv/cicadel/contrib/accounts/accountui"
	"github.com/cicadalabsmv/cicadel/pkg/static"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
	"net/http"
	"strings"
	"time"
)

func (b *Browser) apiTokenPage(options Pages, prefix string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		// same-origin blocks cross-origin Referer leakage while letting browsers
		// send the concrete same-origin Origin header on same-origin POST forms.
		w.Header().Set("Referrer-Policy", "same-origin")
		user, ok := UserFromContext(r.Context())
		if !ok {
			http.Redirect(w, r, prefix+"/login", 303)
			return
		}
		stylesheet, e := static.URL(r.Context(), "accounts", accountui.Stylesheet)
		if e != nil {
			http.Error(w, "Account pages unavailable", 500)
			return
		}
		w.Header().Set("Content-Security-Policy", accountPageCSP(stylesheet))
		p := accountui.Props{Brand: options.Brand, Stylesheet: stylesheet, Title: "API tokens", Username: user.Username, Action: prefix + "/api-tokens", Submit: "Create token", CSRF: b.CSRFToken(r.Context()), Links: []accountui.Link{{Label: "Back to account", URL: prefix}}, Fields: []accountui.Field{{Name: "name", Label: "Name", Type: "text", Required: true}, {Name: "scopes", Label: "Scopes (comma-separated)", Type: "text", Required: true, Hint: "Use the exact permission names this token needs."}, {Name: "expires_at", Label: "Expiry (RFC3339, optional)", Type: "text"}}}
		status := 200
		if r.Method == "POST" {
			if e = r.ParseForm(); e != nil {
				http.Error(w, "Invalid form", 400)
				return
			}
			if r.URL.Path == prefix+"/api-tokens/revoke" {
				if e = b.service.RevokeAPIToken(r.Context(), user.ID, r.PostForm.Get("id")); e != nil {
					p.Error = "Token could not be revoked"
					status = 404
				} else {
					p.Notice = "Token revoked"
				}
			} else {
				var expiry *time.Time
				if v := r.PostForm.Get("expires_at"); v != "" {
					when, e := time.Parse(time.RFC3339, v)
					if e != nil {
						p.Error = "Enter an RFC3339 expiry"
						status = 422
					} else {
						expiry = &when
					}
				}
				if status == 200 {
					_, secret, e := b.service.CreateAPIToken(r.Context(), user.ID, r.PostForm.Get("name"), strings.Split(r.PostForm.Get("scopes"), ","), expiry)
					if e != nil {
						p.Error = "Token could not be created"
						status = 422
					} else {
						p.Notice = "Copy this secret now. It will not be shown again: " + secret
					}
				}
			}
		}
		rows, e := b.service.ListAPITokens(r.Context(), user.ID)
		if e != nil {
			http.Error(w, "Tokens unavailable", 503)
			return
		}
		for _, item := range rows {
			detail := item.Name + " (" + item.ID + ")"
			if item.RevokedAt != nil {
				detail += " — revoked"
			} else {
				p.Actions = append(p.Actions, accountui.Action{Label: "Revoke " + item.Name, URL: prefix + "/api-tokens/revoke", Fields: []accountui.Field{{Name: "id", Value: item.ID}}})
			}
			p.Details = append(p.Details, detail)
		}
		page := options.Page
		if page.Body == nil {
			page = accountui.Page
		}
		if e = (ui.Renderer{}).HTML(r.Context(), w, status, page.Call(p, accountui.Slots{})); e != nil && !ui.Committed(e) {
			http.Error(w, "Account page unavailable", 500)
		}
	}
}

package upload

import (
	"context"
	"net/http"
	"net/url"
)

type batchKey struct{}

// Middleware parses the multipart body once, publishes text values as
// PostForm, and removes temporary files after the complete handler chain.
// Session CSRF may run outside it (the usual order, for example under
// accounts Browser.Middleware): CSRF only peeks at the csrf_token field, so
// the upload's limit and parse still apply. CSRF inside it reads the token
// from PostForm. Config can load trusted existing keys after authentication.
// The handler uses FromRequest instead of parsing the consumed body again.
func Middleware(config func(*http.Request) (Config, error)) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := config(r)
			if err != nil {
				http.Error(w, "Upload configuration unavailable", 500)
				return
			}
			batch, err := Parse(w, r, c)
			if err != nil {
				http.Error(w, "Invalid upload", 422)
				return
			}
			defer batch.Close()
			r.PostForm = url.Values{}
			for k, v := range batch.Values {
				r.PostForm[k] = append([]string(nil), v...)
			}
			r.Form = url.Values{}
			for k, v := range r.URL.Query() {
				r.Form[k] = append([]string(nil), v...)
			}
			for k, v := range batch.Values {
				r.Form[k] = append([]string(nil), v...)
			}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), batchKey{}, batch)))
		})
	}
}
func FromRequest(r *http.Request) (*Batch, bool) {
	b, ok := r.Context().Value(batchKey{}).(*Batch)
	return b, ok
}

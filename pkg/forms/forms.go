// Package forms provides explicit validation without model reflection.
package forms

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"
)

type Form struct {
	Values url.Values
	Errors map[string]string
}

func Parse(r *http.Request) (*Form, error) {
	if e := r.ParseForm(); e != nil {
		return nil, fmt.Errorf("invalid or oversized form")
	}
	return &Form{r.PostForm, map[string]string{}}, nil
}
func (f *Form) Required(name string, maxRunes int) string {
	v := strings.TrimSpace(f.Values.Get(name))
	if v == "" {
		f.Errors[name] = "This field is required."
	} else if maxRunes > 0 && utf8.RuneCountInString(v) > maxRunes {
		f.Errors[name] = fmt.Sprintf("Use at most %d characters.", maxRunes)
	}
	return v
}
func (f *Form) Valid() bool { return len(f.Errors) == 0 }

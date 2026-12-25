package apptest

import (
	"html"
	"net/url"
	"regexp"
	"testing"
)

var (
	csrfInputTag   = regexp.MustCompile(`(?is)<input\b[^>]*>`)
	csrfInputName  = regexp.MustCompile(`(?i)\bname\s*=\s*["']?csrf_token["'\s/>]`)
	csrfInputValue = regexp.MustCompile(`(?i)\bvalue\s*=\s*["']?([0-9a-f]{64})\b`)
	csrfHeaderJSON = regexp.MustCompile(`(?i)"X-CSRF-Token"\s*:\s*"([0-9a-f]{64})"`)
)

// CSRFToken loads page with this client's cookies and returns the CSRF token the
// page rendered: the hidden csrf_token form field (form.CSRF) or the
// X-CSRF-Token value in hx-headers (layout.Page with Props.CSRFToken). The page
// must answer 2xx. The token belongs to this client's session; other clients
// cannot use it. The test fails when the page renders no token.
func (c *Client) CSRFToken(t testing.TB, page string) string {
	t.Helper()
	res := c.Get(t, page)
	if res.HTTP.StatusCode < 200 || res.HTTP.StatusCode > 299 {
		t.Fatalf("GET %s for CSRF token: status = %d; body: %s", page, res.HTTP.StatusCode, excerpt(res.Body))
	}
	token := findCSRFToken(res.Body)
	if token == "" {
		t.Fatalf("GET %s rendered no csrf_token field or X-CSRF-Token header; body: %s", page, excerpt(res.Body))
	}
	return token
}

// SubmitForm loads page as a browser would, reads its CSRF token and posts
// values with that token as csrf_token to action. values is not modified.
// Use PostForm directly to test missing or forged tokens.
func (c *Client) SubmitForm(t testing.TB, page, action string, values url.Values) *Response {
	t.Helper()
	token := c.CSRFToken(t, page)
	form := url.Values{}
	for key, list := range values {
		form[key] = append([]string(nil), list...)
	}
	form.Set("csrf_token", token)
	return c.PostForm(t, action, form)
}

func findCSRFToken(body []byte) string {
	for _, tag := range csrfInputTag.FindAll(body, -1) {
		if !csrfInputName.Match(tag) {
			continue
		}
		if m := csrfInputValue.FindSubmatch(tag); m != nil {
			return string(m[1])
		}
	}
	// Attribute values are HTML-escaped, so decode before reading hx-headers JSON.
	if m := csrfHeaderJSON.FindStringSubmatch(html.UnescapeString(string(body))); m != nil {
		return m[1]
	}
	return ""
}

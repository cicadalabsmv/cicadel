// Package accountstest provides browser login helpers for application tests.
package accountstest

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

var csrfToken = regexp.MustCompile(`name="csrf_token" value="([a-f0-9]+)"`)

// Login signs in through the real browser page and CSRF flow against a live
// HTTP origin (for example an httptest.Server) using a standard *http.Client
// with a cookie jar; the returned cookies remain available to later requests.
//
// For in-process *apptest.Client tests (such as apptest.StartProject), use
// CookieLogin (or CreateAndLogin / LoginStaff / LoginSuperuser) instead.
func Login(t testing.TB, client *http.Client, origin, username, password string) {
	t.Helper()
	if client == nil || client.Jar == nil {
		t.Fatal("accountstest.Login requires a client with a cookie jar")
	}
	page, err := client.Get(strings.TrimRight(origin, "/") + "/accounts/login")
	if err != nil {
		t.Fatal(err)
	}
	data, readErr := io.ReadAll(io.LimitReader(page.Body, 1<<20))
	page.Body.Close()
	if readErr != nil || page.StatusCode != http.StatusOK {
		t.Fatalf("login page: %d: %v", page.StatusCode, readErr)
	}
	match := csrfToken.FindSubmatch(data)
	if len(match) != 2 {
		t.Fatal("login page has no CSRF token")
	}
	form := url.Values{"username": {username}, "password": {password}, "csrf_token": {string(match[1])}}
	res, err := client.PostForm(strings.TrimRight(origin, "/")+"/accounts/login", form)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusSeeOther {
		t.Fatal(fmt.Errorf("login failed: HTTP %d", res.StatusCode))
	}
}

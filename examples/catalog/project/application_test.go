package project

import (
	"context"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"golang.org/x/crypto/bcrypt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

func TestCatalogAdmin(t *testing.T) {
	fixture := postgres.New(t)
	dsn := fixture.URL
	// Basic Auth verifies this fixture on every request. Exercise the real
	// password comparison at minimum cost for the admin workflow.
	hash, e := bcrypt.GenerateFromPassword([]byte("catalog test passphrase"), bcrypt.MinCost)
	if e != nil {
		t.Fatal(e)
	}
	t.Setenv("DATABASE_URL", dsn)
	t.Setenv("CICADEL_DEBUG", "true")
	t.Setenv("CICADEL_SECURE_COOKIES", "false")
	t.Setenv("CICADEL_CATALOG_PASSWORD_HASH", string(hash))
	t.Setenv("CICADEL_CATALOG_CURSOR_KEY", "catalog-example-test-cursor-key-32-bytes")
	ctx := context.Background()
	m, close, e := Build(ctx, io.Discard)
	if e != nil {
		t.Fatal(e)
	}
	defer close()
	if e = m.Run(ctx, []string{"migrate"}); e != nil {
		t.Fatal(e)
	}
	if e = m.App.Start(ctx); e != nil {
		t.Fatal(e)
	}
	server := httptest.NewServer(m.App)
	defer server.Close()
	client := server.Client()
	jar, _ := cookiejar.New(nil)
	client.Jar = jar
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	request := func(method, path, username string, values url.Values) (int, string) {
		req, _ := http.NewRequest(method, server.URL+path, strings.NewReader(values.Encode()))
		if method == "POST" {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		if username != "" {
			req.SetBasicAuth(username, "catalog test passphrase")
		}
		res, e := client.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}
	tokenRE := regexp.MustCompile(`name="csrf_token" value="([a-f0-9]+)"`)
	token := func(path string) string {
		status, body := request("GET", path, "editor", nil)
		match := tokenRE.FindStringSubmatch(body)
		if status != 200 || len(match) != 2 {
			t.Fatalf("page: %d %s", status, body)
		}
		return match[1]
	}
	if status, body := request("GET", "/admin/categories/", "", nil); status != 403 {
		t.Fatal(status, body)
	}
	csrf := token("/admin/categories/new")
	if status, body := request("POST", "/admin/categories/new", "editor", url.Values{"csrf_token": {csrf}, "Name": {"<Books>"}, "ID": {"999"}}); status != 303 {
		t.Fatalf("create category %d %s", status, body)
	}
	if status, body := request("GET", "/admin/categories/", "editor", nil); status != 200 || strings.Contains(body, "<Books>") || !strings.Contains(body, "&lt;Books&gt;") {
		t.Fatalf("escaped list %d %s", status, body)
	}
	csrf = token("/admin/products/new")
	if status, body := request("POST", "/admin/products/new", "editor", url.Values{"csrf_token": {csrf}, "Name": {"First"}, "PriceCents": {"100"}, "CategoryID": {"1"}}); status != 303 {
		t.Fatalf("create product %d %s", status, body)
	}
	csrf = token("/admin/products/1")
	if status, body := request("POST", "/admin/products/1", "editor", url.Values{"csrf_token": {csrf}, "Name": {"Changed"}, "PriceCents": {"200"}, "CategoryID": {"1"}}); status != 303 {
		t.Fatalf("update %d %s", status, body)
	}
	if status, body := request("GET", "/", "", nil); status != 200 || !strings.Contains(body, "Changed") || !strings.Contains(body, "Books") {
		t.Fatalf("related public API %d %s", status, body)
	}
	// List search, category filter, ordering and bulk actions through the real middleware.
	for _, name := range []string{"Second", "Third"} {
		csrf = token("/admin/products/new")
		if status, body := request("POST", "/admin/products/new", "editor", url.Values{"csrf_token": {csrf}, "Name": {name}, "PriceCents": {"50"}, "CategoryID": {"1"}}); status != 303 {
			t.Fatalf("create %s %d %s", name, status, body)
		}
	}
	if status, body := request("GET", "/admin/products/?q=sec&CategoryID=1&o=-PriceCents", "editor", nil); status != 200 || !strings.Contains(body, "Second") || strings.Contains(body, "Third") || !strings.Contains(body, `<option value="1" selected>&lt;Books&gt;</option>`) || strings.Contains(body, `value="delete"`) {
		t.Fatalf("filtered list %d %s", status, body)
	}
	if status, body := request("GET", "/admin/products/?q=Books", "editor", nil); status != 200 || !strings.Contains(body, "Changed") || !strings.Contains(body, "Second") || !strings.Contains(body, "3 results") {
		t.Fatalf("related category search %d %s", status, body)
	}
	if status, _ := request("GET", "/admin/products/?CategoryID=2", "editor", nil); status != 400 {
		t.Fatal("unknown category accepted", status)
	}
	csrf = token("/admin/products/")
	if status, _ := request("POST", "/admin/products/actions", "editor", url.Values{"csrf_token": {csrf}, "action": {"delete"}, "_selected": {"2"}}); status != 403 {
		t.Fatal("editor bulk deleted", status)
	}
	if status, _ := request("POST", "/admin/products/actions", "manager", url.Values{"action": {"delete"}, "_selected": {"2"}}); status != 403 {
		t.Fatal("bulk action without CSRF token", status)
	}
	if status, body := request("POST", "/admin/products/actions?q=d", "manager", url.Values{"csrf_token": {csrf}, "action": {"delete"}, "_selected": {"2", "3"}}); status != 303 {
		t.Fatalf("manager bulk delete %d %s", status, body)
	}
	if _, body := request("GET", "/admin/products/", "manager", nil); strings.Contains(body, "Second") || strings.Contains(body, "Third") || !strings.Contains(body, "1 result<") {
		t.Fatalf("after bulk delete %s", body)
	}
	if status, _ := request("POST", "/admin/products/1/delete", "editor", url.Values{"csrf_token": {csrf}}); status != 403 {
		t.Fatal("editor deleted", status)
	}
	if status, body := request("POST", "/admin/products/1/delete", "manager", url.Values{"csrf_token": {csrf}}); status != 303 {
		t.Fatalf("manager delete %d %s", status, body)
	}
}

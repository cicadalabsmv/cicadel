package project

import (
	"context"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

func TestArticlesWorkflow(t *testing.T) {
	fixture := postgres.New(t)
	dsn := fixture.URL
	t.Setenv("DATABASE_URL", dsn)
	t.Setenv("CICADEL_DEBUG", "true")
	t.Setenv("CICADEL_SECURE_COOKIES", "false")
	t.Setenv("CICADEL_USER_PASSWORD", "correct horse battery staple")
	ctx := context.Background()
	m, close, e := Build(ctx, io.Discard)
	if e != nil {
		t.Fatal(e)
	}
	defer close()
	if e = m.Run(ctx, []string{"migrate"}); e != nil {
		t.Fatal(e)
	}
	for _, name := range []string{"alice", "bob"} {
		if e = m.Run(ctx, []string{"createuser", name}); e != nil {
			t.Fatal(e)
		}
	}
	server := httptest.NewServer(m.App)
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := server.Client()
	client.Jar = jar
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	request := func(method, path string, values url.Values) (int, string, string) {
		var req *http.Request
		if method == "POST" {
			req, _ = http.NewRequest(method, server.URL+path, strings.NewReader(values.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		} else {
			req, _ = http.NewRequest(method, server.URL+path, nil)
		}
		res, e := client.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b), res.Header.Get("Location")
	}
	tokenRE := regexp.MustCompile(`name="csrf_token" value="([a-f0-9]+)"`)
	token := func(path string) string {
		status, body, _ := request("GET", path, nil)
		match := tokenRE.FindStringSubmatch(body)
		if status != 200 || len(match) != 2 {
			t.Fatalf("token page %s: %d %s", path, status, body)
		}
		return match[1]
	}
	if status, _, _ := request("GET", "/articles/new", nil); status != 401 {
		t.Fatal(status)
	}
	csrf := token("/login")
	if status, _, _ := request("POST", "/login", url.Values{"username": {"alice"}, "password": {"correct horse battery staple"}}); status != 403 {
		t.Fatal(status)
	}
	login := func(name string) {
		csrf = token("/login")
		if status, body, _ := request("POST", "/login", url.Values{"csrf_token": {csrf}, "username": {name}, "password": {"correct horse battery staple"}}); status != 303 {
			t.Fatalf("login: %d %s", status, body)
		}
	}
	login("alice")
	csrf = token("/articles/new")
	if status, body, _ := request("POST", "/articles/new", url.Values{"csrf_token": {csrf}, "title": {""}, "body": {"body"}}); status != 422 || !strings.Contains(body, "This field is required") {
		t.Fatalf("validation: %d %s", status, body)
	}
	status, body, location := request("POST", "/articles/new", url.Values{"csrf_token": {csrf}, "title": {"<script>hello</script>"}, "body": {"A body"}})
	if status != 303 {
		t.Fatalf("create: %d %s", status, body)
	}
	if status, body, _ = request("GET", location, nil); status != 200 || strings.Contains(body, "<script>") {
		t.Fatalf("escaped detail: %d %s", status, body)
	}
	if status, body, _ = request("GET", "/api/articles", nil); status != 200 || strings.Contains(body, "PasswordHash") {
		t.Fatalf("api: %d %s", status, body)
	}
	csrf = token(location + "/edit")
	if status, body, _ = request("POST", location+"/edit", url.Values{"csrf_token": {csrf}, "title": {"Edited"}, "body": {"New body"}}); status != 303 {
		t.Fatalf("edit: %d %s", status, body)
	}
	csrf = token("/")
	if status, _, _ = request("POST", "/logout", url.Values{"csrf_token": {csrf}}); status != 303 {
		t.Fatal(status)
	}
	login("bob")
	if status, _, _ = request("GET", location+"/edit", nil); status != 403 {
		t.Fatal("other author can edit", status)
	}
	csrf = token("/")
	if status, _, _ = request("POST", location+"/edit", url.Values{"csrf_token": {csrf}, "title": {"stolen"}, "body": {"stolen"}}); status != 403 {
		t.Fatal("other author can update", status)
	}
}

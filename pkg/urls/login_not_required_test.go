package urls

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

func TestLoginNotRequiredMetadataAndInclude(t *testing.T) {
	called := false
	ok := func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	}

	routes := []Route{
		Path("GET", "/", "home", ok),
		LoginNotRequired(Path("GET", "/health", "health", ok)),
	}
	routes = append(routes, Include("/public", "public",
		LoginNotRequiredRoutes(
			Path("GET", "/", "index", ok),
			Path("GET", "/posts/{slug:slug}", "post", ok),
		)...,
	)...)
	routes = append(routes, Include("/mixed", "mixed",
		Path("GET", "/private", "private", ok),
		LoginNotRequired(Path("GET", "/open/{id:int}", "open", ok)),
	)...)

	r, err := New(routes...)
	if err != nil {
		t.Fatal(err)
	}

	got := r.Routes()
	want := map[string]bool{
		"home":          false,
		"health":        true,
		"public:index":  true,
		"public:post":   true,
		"mixed:private": false,
		"mixed:open":    true,
	}
	if len(got) != len(want) {
		t.Fatalf("got %d routes, want %d", len(got), len(want))
	}
	for _, info := range got {
		expected, exists := want[info.Name]
		if !exists {
			t.Fatalf("unexpected route %q", info.Name)
		}
		if info.LoginNotRequired != expected {
			t.Errorf("route %q LoginNotRequired = %v, want %v", info.Name, info.LoginNotRequired, expected)
		}
		data, err := json.Marshal(info)
		if err != nil {
			t.Fatal(err)
		}
		hasField := strings.Contains(string(data), `"login_not_required":true`)
		if hasField != expected {
			t.Errorf("route %q JSON = %s; want login_not_required=%v", info.Name, data, expected)
		}
	}
	if called {
		t.Fatal("handler executed during route inspection")
	}
}

func TestRouterMatch(t *testing.T) {
	executed := false
	handler := func(w http.ResponseWriter, r *http.Request) {
		executed = true
		w.WriteHeader(http.StatusOK)
	}
	yearRe := regexp.MustCompile(`^[0-9]{4}$`)
	r, err := NewWith(Options{
		Converters: map[string]Converter{
			"year": {Match: yearRe.MatchString},
		},
	},
		Path("GET", "/", "home", handler),
		LoginNotRequired(Path("GET", "/health", "health", handler)),
		Path("GET", "/items/", "items:list", handler),
		Path("POST", "/items/", "items:create", handler),
		LoginNotRequired(Path("GET", "/posts/{id:int}", "posts:detail", handler)),
		Path("GET", "/archive/{year:year}/{slug:str}", "archive:entry", handler),
		LoginNotRequired(Path("GET", "/files/{rel...}", "files:serve", handler)),
		NotFound("/", "site:404", handler),
		MethodNotAllowed("/", "site:405", handler),
	)
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name             string
		method, path     string
		wantOK           bool
		wantName         string
		wantNotRequired  bool
	}{
		{"exact root", "GET", "/", true, "home", false},
		{"HEAD matches GET", "HEAD", "/health", true, "health", true},
		{"trailing slash exact", "GET", "/items/", true, "items:list", false},
		{"trailing slash missing", "GET", "/items", false, "", false},
		{"trailing slash subtree", "GET", "/items/extra", false, "", false},
		{"POST match", "POST", "/items/", true, "items:create", false},
		{"wrong method 405", "DELETE", "/items/", false, "", false},
		{"missing path 404", "GET", "/missing", false, "", false},
		{"converter match int", "GET", "/posts/42", true, "posts:detail", true},
		{"converter mismatch int", "GET", "/posts/abc", false, "", false},
		{"converter mismatch negative", "GET", "/posts/-1", false, "", false},
		{"custom converter match", "GET", "/archive/2026/hello%20world", true, "archive:entry", false},
		{"custom converter mismatch year", "GET", "/archive/26/hello", false, "", false},
		{"encoded slash rejected by str", "GET", "/archive/2026/a%2Fb", false, "", false},
		{"wildcard match", "GET", "/files/a/b/c.txt", true, "files:serve", true},
		{"wildcard empty rejected", "GET", "/files/", false, "", false},
		{"wildcard traversal rejected", "GET", "/files/a/%2e%2e/secret", false, "", false},
		{"wildcard trailing slash rejected", "GET", "/files/a/b/", false, "", false},
		{"clean-path redirect is unmatched", "GET", "/posts//42", false, "", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			info, ok := r.Match(req)
			if ok != tc.wantOK {
				t.Fatalf("Match(%s %s) ok = %v, want %v (info=%+v)", tc.method, tc.path, ok, tc.wantOK, info)
			}
			if ok {
				if info.Name != tc.wantName || info.LoginNotRequired != tc.wantNotRequired {
					t.Fatalf("Match(%s %s) = %+v, want name=%q login_not_required=%v", tc.method, tc.path, info, tc.wantName, tc.wantNotRequired)
				}
			}
		})
	}
	if executed {
		t.Fatal("Router.Match executed a route handler")
	}

	var nilRouter *Router
	if _, ok := nilRouter.Match(httptest.NewRequest("GET", "/", nil)); ok {
		t.Fatal("nil router matched")
	}
	if _, ok := r.Match(nil); ok {
		t.Fatal("nil request matched")
	}
}

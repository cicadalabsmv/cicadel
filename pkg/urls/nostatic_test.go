package urls_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

func TestNoStaticHelpersAndPreservation(t *testing.T) {
	noop := func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }

	single := urls.NoStatic(urls.Path("GET", "/preview", "preview", noop))
	if !single.NoStatic {
		t.Fatal("NoStatic did not set Route.NoStatic")
	}

	// Verify NoStaticRoutes does not mutate input slice and sets NoStatic on every route.
	orig := []urls.Route{
		urls.Path("GET", "/dashboard", "dashboard", noop),
		urls.LoginNotRequired(urls.Path("POST", "/webhook", "webhook", noop)),
	}
	marked := urls.NoStaticRoutes(orig...)
	if orig[0].NoStatic || orig[1].NoStatic {
		t.Fatal("NoStaticRoutes mutated original routes")
	}
	if !marked[0].NoStatic || !marked[1].NoStatic || !marked[1].LoginNotRequired {
		t.Fatalf("unexpected NoStaticRoutes result: %+v", marked)
	}

	// Verify Include preserves NoStatic and LoginNotRequired.
	included := urls.Include("/admin", "admin",
		urls.NoStatic(urls.Path("GET", "/", "index", noop)),
		urls.Path("GET", "/health", "health", noop),
	)
	includedBatch := urls.Include("/internal", "internal", urls.NoStaticRoutes(
		urls.Path("GET", "/metrics", "metrics", noop),
		urls.Path("POST", "/rebuild", "rebuild", noop),
	)...)

	all := append([]urls.Route{
		urls.LoginNotRequired(urls.Path("GET", "/", "home", noop)),
		single,
	}, included...)
	all = append(all, includedBatch...)

	router, err := urls.New(all...)
	if err != nil {
		t.Fatalf("urls.New: %v", err)
	}

	byName := map[string]urls.RouteInfo{}
	for _, info := range router.Routes() {
		byName[info.Name] = info
	}

	wantNoStatic := map[string]bool{
		"home":             false,
		"preview":          true,
		"admin:index":      true,
		"admin:health":     false,
		"internal:metrics": true,
		"internal:rebuild": true,
	}
	for name, want := range wantNoStatic {
		info, ok := byName[name]
		if !ok {
			t.Fatalf("missing route %q in Router.Routes()", name)
		}
		if info.NoStatic != want {
			t.Errorf("route %q: NoStatic=%v, want %v", name, info.NoStatic, want)
		}
	}

	// Verify Router.Match also preserves NoStatic.
	req := httptest.NewRequest(http.MethodGet, "/admin/", nil)
	matched, ok := router.Match(req)
	if !ok || !matched.NoStatic {
		t.Fatalf("Router.Match(/admin/) = %+v, %v; want NoStatic=true", matched, ok)
	}

	// Verify JSON serialization omits false and emits true.
	bFalse, err := json.Marshal(byName["home"])
	if err != nil {
		t.Fatal(err)
	}
	if string(bFalse) != `{"method":"GET","path":"/","name":"home","login_not_required":true}` {
		t.Fatalf("unexpected JSON for non-NoStatic route: %s", bFalse)
	}
	bTrue, err := json.Marshal(byName["admin:index"])
	if err != nil {
		t.Fatal(err)
	}
	if string(bTrue) != `{"method":"GET","path":"/admin/","name":"admin:index","no_static":true}` {
		t.Fatalf("unexpected JSON for NoStatic route: %s", bTrue)
	}
}

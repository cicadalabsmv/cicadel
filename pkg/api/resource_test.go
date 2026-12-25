package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/cache"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/middleware/cors"
	"github.com/cicadalabsmv/cicadel/pkg/middleware/ratelimit"
	"github.com/cicadalabsmv/cicadel/pkg/response"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"gorm.io/gorm"
)

type apiNote struct {
	ID     int64 `gorm:"primaryKey"`
	Title  string
	Secret string
}

func (apiNote) TableName() string { return "api_extra01_notes" }

type noteInput struct {
	Title string `json:"title" api:"required"`
}
type noteOutput struct {
	ID    int64  `json:"id"`
	Title string `json:"title"`
}

func noteResource(db *gorm.DB, prefix string) Resource[apiNote, noteInput, noteOutput] {
	return Resource[apiNote, noteInput, noteOutput]{DB: db, Scope: func(_ *http.Request, q *gorm.DB) *gorm.DB { return q }, Projection: Projection[apiNote, noteOutput]{Map: func(m apiNote) noteOutput { return noteOutput{m.ID, m.Title} }}, Apply: func(m *apiNote, in noteInput, partial bool) error {
		if !partial || in.Title != "" {
			m.Title = in.Title
		}
		return nil
	}, Prefix: prefix, Name: "notes", Public: true, List: ListOptions{Filters: map[string]string{"title": "title"}, Search: []string{"title"}, Ordering: map[string]string{"title": "title"}, CursorKey: []byte("0123456789abcdef0123456789abcdef"), PageSize: 2, MaxPageSize: 3}}
}
func apiTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("CICADEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires CICADEL_TEST_DATABASE_URL")
	}
	s := settings.Defaults()
	s.DatabaseURL = dsn
	db, e := database.Open(t.Context(), s)
	if e != nil {
		t.Fatal(e)
	}
	pool, _ := db.DB()
	t.Cleanup(func() { pool.Close() })
	if e = db.Exec(`DROP TABLE IF EXISTS api_extra01_notes; CREATE TABLE api_extra01_notes (id BIGSERIAL PRIMARY KEY,title TEXT NOT NULL UNIQUE,secret TEXT NOT NULL DEFAULT '')`).Error; e != nil {
		t.Fatal(e)
	}
	return db
}
func serve(t *testing.T, h http.Handler, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}
func TestResourcePostgres(t *testing.T) {
	db := apiTestDB(t)
	reg := NewRegistry()
	if e := RegisterResource(reg, noteResource(db, "/api/v1/")); e != nil {
		t.Fatal(e)
	}
	if e := RegisterResource(reg, noteResource(db, "/api/v2/")); e != nil {
		t.Fatal(e)
	}
	if e := reg.Action(Route{Name: "v1:notes:ping", Method: "POST", Path: "/api/v1/notes/{id}/ping/", Request: reflect.TypeFor[noteInput](), Response: reflect.TypeFor[noteOutput](), Public: true}, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = response.JSON(w, 200, map[string]string{"ok": "yes"})
	})); e != nil {
		t.Fatal(e)
	}
	router, e := reg.Router()
	if e != nil {
		t.Fatal(e)
	}
	h := Boundary(router)
	if len(reg.Routes()) != 13 {
		t.Fatalf("routes %d", len(reg.Routes()))
	}
	path, e := router.Reverse("v1:notes:ping", map[string]string{"id": "1"})
	if e != nil || path != "/api/v1/notes/1/ping/" {
		t.Fatalf("reverse %s: %v", path, e)
	}
	if w := serve(t, h, "POST", path, "", nil); w.Code != 200 {
		t.Fatalf("action %d", w.Code)
	}
	meta := reg.Routes()
	if meta[0].Response == nil || len(meta[0].Parameters) == 0 {
		t.Fatal("missing list metadata")
	}
	meta[0].Parameters[0] = "corrupt"
	if reg.Routes()[0].Parameters[0] == "corrupt" {
		t.Fatal("registry snapshot mutated")
	}
	post := serve(t, h, "POST", "/api/v1/notes/", `{"title":"first"}`, map[string]string{"Content-Type": "application/json"})
	if post.Code != 201 || post.Header().Get("ETag") == "" || post.Header().Get("Location") != "/api/v1/notes/1/" || strings.Contains(post.Body.String(), "secret") {
		t.Fatalf("create: %d %s", post.Code, post.Body.String())
	}
	loc := post.Header().Get("Location")
	get := serve(t, h, "GET", loc, "", nil)
	if get.Code != 200 || get.Header().Get("ETag") == "" {
		t.Fatalf("get: %d", get.Code)
	}
	if w := serve(t, h, "PUT", loc, `{"title":"second"}`, map[string]string{"Content-Type": "application/json", "If-Match": "\"bad\""}); w.Code != 412 {
		t.Fatalf("stale put: %d", w.Code)
	}
	put := serve(t, h, "PUT", loc, `{"title":"second"}`, map[string]string{"Content-Type": "application/json", "If-Match": get.Header().Get("ETag")})
	if put.Code != 200 || put.Header().Get("ETag") == "" {
		t.Fatalf("put %d %s", put.Code, put.Body.String())
	}
	patch := serve(t, h, "PATCH", loc, `{"title":"third"}`, map[string]string{"Content-Type": "application/json"})
	if patch.Code != 200 || patch.Header().Get("ETag") == "" {
		t.Fatalf("patch %d", patch.Code)
	}
	emptyPatch := serve(t, h, "PATCH", loc, `{}`, map[string]string{"Content-Type": "application/json"})
	if emptyPatch.Code != 200 || !strings.Contains(emptyPatch.Body.String(), `"title":"third"`) {
		t.Fatalf("partial patch %d %s", emptyPatch.Code, emptyPatch.Body.String())
	}
	invalidPatch := serve(t, h, "PATCH", loc, `{"title":""}`, map[string]string{"Content-Type": "application/json"})
	if invalidPatch.Code != 422 {
		t.Fatalf("invalid partial patch %d", invalidPatch.Code)
	}
	if w := serve(t, h, "GET", "/api/v2/notes/1/", "", nil); w.Code != 200 {
		t.Fatalf("v2 %d", w.Code)
	}
	if w := serve(t, h, "DELETE", loc, "", nil); w.Code != 204 {
		t.Fatalf("delete %d", w.Code)
	}
	if w := serve(t, h, "GET", loc, "", nil); w.Code != 404 || !strings.Contains(w.Body.String(), "not_found") {
		t.Fatalf("missing %d %s", w.Code, w.Body.String())
	}
	if w := serve(t, h, "POST", "/api/v1/notes/", `{"title":"third"}`, map[string]string{"Content-Type": "application/json"}); w.Code != 201 {
		t.Fatalf("recreate %d", w.Code)
	}
	if w := serve(t, h, "POST", "/api/v1/notes/", `{"title":"third"}`, map[string]string{"Content-Type": "application/json"}); w.Code != 409 {
		t.Fatalf("unique %d %s", w.Code, w.Body.String())
	}
	if w := serve(t, h, "POST", "/api/v1/notes/", `{"title":"x"}`, map[string]string{"Content-Type": "text/plain"}); w.Code != 415 {
		t.Fatalf("media %d", w.Code)
	}
	if w := serve(t, h, "GET", "/api/v1/notes/", "", map[string]string{"Accept": "text/html"}); w.Code != 406 {
		t.Fatalf("accept %d", w.Code)
	}
	if w := serve(t, h, "POST", loc, "", nil); w.Code != 405 || w.Header().Get("Allow") == "" {
		t.Fatalf("method %d", w.Code)
	}
}
func TestListCursorAndAllowlistPostgres(t *testing.T) {
	db := apiTestDB(t)
	base := db.Where("secret = ?", "")
	original := base.Statement.Context
	reg := NewRegistry()
	if e := RegisterResource(reg, noteResource(base, "/api/v1/")); e != nil {
		t.Fatal(e)
	}
	router, _ := reg.Router()
	h := Boundary(router)
	for _, name := range []string{"a", "c", "e"} {
		if e := db.Create(&apiNote{Title: name}).Error; e != nil {
			t.Fatal(e)
		}
	}
	first := serve(t, h, "GET", "/api/v1/notes/?cursor=&size=2", "", nil)
	if first.Code != 200 {
		t.Fatalf("first %d %s", first.Code, first.Body.String())
	}
	var page struct {
		Results []noteOutput `json:"results"`
		Next    string       `json:"next_cursor"`
	}
	if e := json.Unmarshal(first.Body.Bytes(), &page); e != nil {
		t.Fatal(e)
	}
	if len(page.Results) != 2 || page.Next == "" {
		t.Fatalf("first page %+v", page)
	}
	if e := db.Create(&apiNote{Title: "z"}).Error; e != nil {
		t.Fatal(e)
	}
	second := serve(t, h, "GET", "/api/v1/notes/?cursor="+page.Next+"&size=2", "", nil)
	var next struct {
		Results []noteOutput `json:"results"`
	}
	_ = json.Unmarshal(second.Body.Bytes(), &next)
	if second.Code != 200 || len(next.Results) != 2 || next.Results[0].Title != "e" || next.Results[1].Title != "z" {
		t.Fatalf("second %d %s", second.Code, second.Body.String())
	}
	for _, path := range []string{"?title%3Bdrop=x", "?order=title%3BDROP", "?title=x%27%20OR%201%3D1--", "?cursor=" + page.Next + "x"} {
		w := serve(t, h, "GET", "/api/v1/notes/"+path, "", nil)
		if strings.Contains(path, "title=x") {
			if w.Code != 200 || !strings.Contains(w.Body.String(), `"results":[]`) {
				t.Fatalf("bound value %d %s", w.Code, w.Body.String())
			}
		} else if w.Code != 400 {
			t.Fatalf("hostile %s: %d", path, w.Code)
		}
	}
	p := serve(t, h, "GET", "/api/v1/notes/?page=2&size=2&order=title", "", nil)
	if p.Code != 200 || !strings.Contains(p.Body.String(), `"total":4`) {
		t.Fatalf("page %d %s", p.Code, p.Body.String())
	}
	if st := base.Statement; st.Context != original || st.Model != nil || st.Dest != nil || len(st.Clauses) != 1 {
		t.Fatal("list mutated the resource's base query")
	}
}

type testIdentity struct{}

func (testIdentity) UserID(r *http.Request) (string, bool) {
	return r.Header.Get("X-User"), r.Header.Get("X-User") != ""
}
func (testIdentity) TokenID(r *http.Request) (string, bool) {
	return r.Header.Get("X-Token"), r.Header.Get("X-Token") != ""
}
func TestThrottlesAndCORS(t *testing.T) {
	mem, e := cache.NewMemoryBackend(100, 1024)
	if e != nil {
		t.Fatal(e)
	}
	registry, e := cache.NewRegistry(map[string]cache.Alias{"limits": {Backend: mem, Namespace: "api-test", Version: "1"}})
	if e != nil {
		t.Fatal(e)
	}
	client, e := registry.Lookup("limits")
	if e != nil {
		t.Fatal(e)
	}
	for _, kind := range []ThrottleKey{ThrottleUser, ThrottleToken, ThrottleClient} {
		cfg := ratelimit.Config{Cache: client, Name: "test-" + string(kind), Limit: 1, Window: time.Minute}
		th, e := NewThrottle(cfg, kind, testIdentity{})
		if e != nil {
			t.Fatal(e)
		}
		h := th.Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) }))
		headers := map[string]string{"X-User": "u", "X-Token": "t"}
		first := serve(t, h, "GET", "/api/v1/notes/", "", headers)
		second := serve(t, h, "GET", "/api/v1/notes/", "", headers)
		if first.Code != 200 || second.Code != 429 || second.Header().Get("Retry-After") == "" || second.Header().Get("RateLimit-Limit") != "1" {
			t.Fatalf("%s: %d %d", kind, first.Code, second.Code)
		}
	}
	policy, e := cors.New(cors.Config{AllowedOrigins: []string{"https://example.com"}, AllowedMethods: []string{"GET", "OPTIONS"}})
	if e != nil {
		t.Fatal(e)
	}
	h, e := PrefixCORS("/api/v1/", policy, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) }))
	if e != nil {
		t.Fatal(e)
	}
	w := serve(t, h, "GET", "/api/v1/notes/", "", map[string]string{"Origin": "https://example.com"})
	if w.Header().Get("Access-Control-Allow-Origin") == "" {
		t.Fatal("missing cors")
	}
	w = serve(t, h, "GET", "/other/", "", map[string]string{"Origin": "https://example.com"})
	if w.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("cors escaped prefix")
	}
}

func TestResourceOmitETagPostgres(t *testing.T) {
	g := NewRegistry()
	if err := RegisterResourceWithOptions(g, noteResource(apiTestDB(t), "/api/v1/"), WriteOptions{OmitETag: true}); err != nil {
		t.Fatal(err)
	}
	router, err := g.Router()
	if err != nil {
		t.Fatal(err)
	}
	h := Boundary(router)
	const base = "/api/v1/notes/"
	const detail = base + "1/"
	for _, tc := range []struct {
		method, path, body, match string
		status                    int
	}{
		{"POST", base, `{"title":"first"}`, "", 201},
		{"GET", base, "", "", 200},
		{"GET", base + "?cursor=", "", "", 200},
		{"GET", detail, "", "", 200},
		{"PUT", detail, `{"title":"stale"}`, `"stale"`, 412},
		{"PUT", detail, `{"title":"second"}`, response.ETag([]byte(`{"id":1,"title":"first"}`)), 200},
		{"PATCH", detail, `{"title":"third"}`, "", 200},
		{"DELETE", detail, "", `"stale"`, 412},
	} {
		headers := map[string]string{"Content-Type": "application/json"}
		if tc.match != "" {
			headers["If-Match"] = tc.match
		}
		w := serve(t, h, tc.method, tc.path, tc.body, headers)
		if w.Code != tc.status || w.Header().Get("ETag") != "" || w.Body.Len() == 0 {
			t.Fatalf("%s %s: %d %v %s", tc.method, tc.path, w.Code, w.Header(), w.Body)
		}
	}
}

func TestCVEListParameters(t *testing.T) {
	db := apptest.NewDatabase(t).DB
	if err := db.Exec("CREATE TABLE api_extra01_notes (id INTEGER PRIMARY KEY, title TEXT NOT NULL, secret TEXT NOT NULL)").Error; err != nil {
		t.Fatal(err)
	}
	const title = `a%_\b'`
	for i, name := range []string{title, "axxzb", "other"} {
		if err := db.Create(&apiNote{ID: int64(i + 1), Title: name, Secret: "hidden"}).Error; err != nil {
			t.Fatal(err)
		}
	}
	reg := NewRegistry()
	if err := RegisterResource(reg, noteResource(db, "/api/v1/")); err != nil {
		t.Fatal(err)
	}
	router, err := reg.Router()
	if err != nil {
		t.Fatal(err)
	}
	get := func(k, v string) *httptest.ResponseRecorder {
		return serve(t, Boundary(router), "GET", "/api/v1/notes/?"+url.Values{k: {v}}.Encode(), "", nil)
	}
	t.Run("CVE-2021-21263", func(t *testing.T) {
		for _, term := range []string{"%", "_", `\`, "'", title} {
			w := get("q", term)
			var page struct {
				Results []noteOutput `json:"results"`
			}
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &page) != nil || len(page.Results) != 1 || page.Results[0].Title != title || strings.Contains(w.Body.String(), "hidden") {
				t.Errorf("search %q: %d %s", term, w.Code, w.Body)
			}
		}
	})
	t.Run("CVE-2021-35042", func(t *testing.T) {
		for _, term := range []string{"title DESC", "title,secret", "secret", "title\n"} {
			if w := get("order", term); w.Code != 400 {
				t.Errorf("order %q: %d", term, w.Code)
			}
		}
	})
	t.Run("CVE-2012-2661", func(t *testing.T) {
		for _, key := range []string{"title[]", "title[op]", "_connector", "title.key"} {
			if w := get(key, "x"); w.Code != 400 {
				t.Errorf("filter %q: %d", key, w.Code)
			}
		}
	})
}

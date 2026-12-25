package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/fields"
)

type openAPINode struct {
	ID     fields.UUID         `json:"id" readonly:"true"`
	Name   string              `json:"name" api:"required,min=2,max=40"`
	State  string              `json:"state" api:"oneof=draft|active"`
	Price  fields.Decimal      `json:"price"`
	At     time.Time           `json:"at"`
	Child  *openAPINode        `json:"child,omitempty"`
	Labels map[string][]string `json:"labels,omitempty"`
}
type openAPIInput struct {
	Name   string `json:"name" api:"required,min=2,max=40"`
	Email  string `json:"email,omitempty" api:"email"`
	State  string `json:"state" api:"oneof=draft|active"`
	Secret string `json:"secret" writeonly:"true"`
}

func sampleOpenAPI(t *testing.T) *Registry {
	t.Helper()
	g := NewRegistry()
	if err := g.SetAuthenticators(Authenticator{Scheme: "Bearer", Authenticate: func(*http.Request) (*Identity, error) { return nil, nil }}); err != nil {
		t.Fatal(err)
	}
	if err := g.Action(Route{Name: "v1:notes:list", Method: "GET", Path: "/api/v1/notes/", Response: reflect.TypeFor[[]openAPINode](), Permission: "notes.read", Scopes: []string{"notes.read"}, Tags: []string{"notes"}, Parameters: []string{"page", "size", "order"}, ParameterSchemas: map[string]map[string]any{"page": {"type": "integer", "minimum": 1}, "size": {"type": "integer", "minimum": 1, "maximum": 100}, "order": {"type": "string", "enum": []string{"name", "-name"}}}}, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})); err != nil {
		t.Fatal(err)
	}
	if err := g.Action(Route{Name: "v1:notes:create", Method: "POST", Path: "/api/v1/notes/", Request: reflect.TypeFor[openAPIInput](), Response: reflect.TypeFor[openAPINode](), Permission: "notes.create", Summary: "Create note", RequestExample: map[string]any{"name": "Hi"}}, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})); err != nil {
		t.Fatal(err)
	}
	if err := g.Action(Route{Name: "v1:health:get", Method: "GET", Path: "/api/v1/health/", Public: true, Response: reflect.TypeFor[map[string]string]()}, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})); err != nil {
		t.Fatal(err)
	}
	return g
}
func TestOpenAPIGeneration(t *testing.T) {
	g := sampleOpenAPI(t)
	data, err := g.OpenAPI(OpenAPIOptions{Title: "Example", Version: "v1", Servers: []string{"https://api.example.test"}})
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["openapi"] != "3.1.0" || doc["info"].(map[string]any)["version"] != "v1" {
		t.Fatal("incorrect root", string(data))
	}
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	node := schemas["openAPINode"].(map[string]any)
	props := node["properties"].(map[string]any)
	if props["id"].(map[string]any)["format"] != "uuid" || props["at"].(map[string]any)["format"] != "date-time" || props["price"].(map[string]any)["type"] != "string" {
		t.Fatal("special scalars", props)
	}
	if props["child"].(map[string]any)["anyOf"] == nil {
		t.Fatal("nullable recursion", props)
	}
	input := schemas["openAPIInput"].(map[string]any)["properties"].(map[string]any)
	if input["name"].(map[string]any)["minLength"] != float64(2) || input["state"].(map[string]any)["enum"] == nil || input["secret"].(map[string]any)["writeOnly"] != true {
		t.Fatal("validation/projection", input)
	}
	paths := doc["paths"].(map[string]any)
	post := paths["/api/v1/notes/"].(map[string]any)["post"].(map[string]any)
	if post["x-required-permission"] != "notes.create" || post["security"] == nil {
		t.Fatal("auth", post)
	}
	for _, status := range []string{"201", "400", "401", "403", "404", "405", "406", "409", "415", "422", "429"} {
		if post["responses"].(map[string]any)[status] == nil {
			t.Fatalf("missing %s", status)
		}
	}
}
func TestOpenAPIDeterministicGoldenAndReferences(t *testing.T) {
	g := sampleOpenAPI(t)
	o := OpenAPIOptions{Title: "Example", Version: "v1", Servers: []string{"https://api.example.test"}}
	first, err := g.OpenAPI(o)
	if err != nil {
		t.Fatal(err)
	}
	second, err := g.OpenAPI(o)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, second) {
		t.Fatal("unstable output")
	}
	golden := filepath.Join("testdata", "openapi.golden.json")
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.MkdirAll("testdata", 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(golden, first, 0644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, want) {
		t.Fatal("golden changed")
	}
	var doc map[string]any
	if err := json.Unmarshal(first, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["openapi"] == nil || doc["info"] == nil || doc["paths"] == nil {
		t.Fatal("required root fields")
	}
	ids := map[string]bool{}
	for path, raw := range doc["paths"].(map[string]any) {
		for _, v := range raw.(map[string]any) {
			op := v.(map[string]any)
			id := op["operationId"].(string)
			if ids[id] {
				t.Fatal("duplicate operationId", id)
			}
			ids[id] = true
			for _, match := range variablePattern.FindAllStringSubmatch(path, -1) {
				found := false
				for _, p := range op["parameters"].([]any) {
					param := p.(map[string]any)
					if param["in"] == "path" && param["name"] == match[1] && param["required"] == true {
						found = true
					}
				}
				if !found {
					t.Fatal("undeclared path parameter", path, match[1])
				}
			}
		}
	}
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if ref, ok := x["$ref"].(string); ok {
				key := strings.TrimPrefix(ref, "#/components/schemas/")
				if key == ref || doc["components"].(map[string]any)["schemas"].(map[string]any)[key] == nil {
					t.Errorf("unresolved ref %s", ref)
				}
			}
			for _, v := range x {
				walk(v)
			}
		case []any:
			for _, v := range x {
				walk(v)
			}
		}
	}
	walk(doc)
}
func TestOpenAPIHandler(t *testing.T) {
	g := sampleOpenAPI(t)
	h, err := g.OpenAPIHandler(OpenAPIOptions{Title: "Example", Version: "v1", Prefix: "/api/v1/", EnableUI: true})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRecorder()
	h.ServeHTTP(r, httptest.NewRequest("GET", "/api/v1/openapi.json", nil))
	if r.Code != 200 || !strings.Contains(r.Body.String(), `"openapi": "3.1.0"`) {
		t.Fatal(r.Code, r.Body.String())
	}
	etag := r.Header().Get("ETag")
	req := httptest.NewRequest("GET", "/api/v1/openapi.json", nil)
	req.Header.Set("If-None-Match", etag)
	r = httptest.NewRecorder()
	h.ServeHTTP(r, req)
	if r.Code != 304 {
		t.Fatal(r.Code)
	}
	r = httptest.NewRecorder()
	h.ServeHTTP(r, httptest.NewRequest("GET", "/api/v1/docs/", nil))
	if r.Code != 200 || strings.Contains(r.Body.String(), "<script") || !strings.Contains(r.Body.String(), "Create note") {
		t.Fatal(r.Code, r.Body.String())
	}
	protected, err := g.OpenAPIHandler(OpenAPIOptions{Title: "Example", Version: "v1", RequireAuthentication: true})
	if err != nil {
		t.Fatal(err)
	}
	r = httptest.NewRecorder()
	protected.ServeHTTP(r, httptest.NewRequest("GET", "/api/openapi.json", nil))
	if r.Code != 401 {
		t.Fatal(r.Code)
	}
	if err := g.SetAuthenticators(Authenticator{Scheme: "Bearer", Authenticate: func(r *http.Request) (*Identity, error) {
		if r.Header.Get("Authorization") == "Bearer valid" {
			return &Identity{User: 7}, nil
		}
		return nil, nil
	}}); err != nil {
		t.Fatal(err)
	}
	protected, err = g.OpenAPIHandler(OpenAPIOptions{Title: "Example", Version: "v1", RequireAuthentication: true})
	if err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest("GET", "/api/openapi.json", nil)
	req.Header.Set("Authorization", "Bearer valid")
	r = httptest.NewRecorder()
	protected.ServeHTTP(r, req)
	if r.Code != 200 {
		t.Fatal(r.Code)
	}
}
func TestOpenAPIValidationRules(t *testing.T) {
	if err := Validate(openAPIInput{Name: "hello", State: "bad"}); err == nil {
		t.Fatal("oneof accepted invalid")
	}
}

func TestOpenAPIPathParametersAndHiddenRoutes(t *testing.T) {
	g := NewRegistry()
	h := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	if err := g.Action(Route{Name: "v1:notes:detail", Method: "GET", Path: "/api/v1/notes/{id}/", Public: true, PathType: reflect.TypeFor[struct {
		ID int `path:"id" api:"min=1"`
	}](), Response: reflect.TypeFor[openAPINode]()}, h); err != nil {
		t.Fatal(err)
	}
	if err := g.Action(Route{Name: "v1:internal", Method: "GET", Path: "/api/v1/internal/", Public: true, Hidden: true}, h); err != nil {
		t.Fatal(err)
	}
	data, err := g.OpenAPI(OpenAPIOptions{Title: "Example", Version: "v1"})
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	paths := doc["paths"].(map[string]any)
	if paths["/api/v1/internal/"] != nil {
		t.Fatal("hidden route leaked")
	}
	param := paths["/api/v1/notes/{id}/"].(map[string]any)["get"].(map[string]any)["parameters"].([]any)[0].(map[string]any)
	if param["name"] != "id" || param["in"] != "path" || param["required"] != true || param["schema"].(map[string]any)["minimum"] != float64(1) {
		t.Fatal(param)
	}
}

func TestOpenAPIRepresentationOptions(t *testing.T) {
	g := NewRegistry()
	if err := RegisterResourceWithOptions(g, noteResource(nil, "/api/v1/"), WriteOptions{OmitETag: true}); err != nil {
		t.Fatal(err)
	}
	parent := NewRegistry()
	if err := parent.Include(g); err != nil {
		t.Fatal(err)
	}
	data, err := parent.OpenAPI(OpenAPIOptions{Title: "Notes", Version: "v1"})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte(`"ETag"`)) || !bytes.Contains(data, []byte(`"Link"`)) {
		t.Fatal("expected pagination links without ETag", string(data))
	}
	b := schemaBuilder{}
	if schema := b.schema(reflect.TypeFor[UTCTime]()); schema["format"] != "date-time" || schema["type"] != "string" {
		t.Fatal(schema)
	}
}

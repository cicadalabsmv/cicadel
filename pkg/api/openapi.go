package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/fields"
)

// OpenAPIOptions controls the generated document and its HTTP representation.
// Version and Servers are deployment metadata supplied by the project.
type OpenAPIOptions struct {
	Title, Version        string
	Servers               []string
	Prefix                string
	RequireAuthentication bool
	DisableDocument       bool
	EnableUI              bool
}

// OpenAPI returns stable, indented OpenAPI 3.1 JSON for the registry snapshot.
var (
	openAPIMethodPattern = regexp.MustCompile(`^(GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS)$`)
	operationIDPattern   = regexp.MustCompile(`[^A-Za-z0-9_]+`)
	schemaNamePattern    = regexp.MustCompile(`[^A-Za-z0-9._-]`)
)

func (g *Registry) OpenAPI(o OpenAPIOptions) ([]byte, error) {
	if g == nil || o.Title == "" || o.Version == "" {
		return nil, fmt.Errorf("api: OpenAPI title and version are required")
	}
	schemas := &schemaBuilder{definitions: map[string]any{}, names: map[reflect.Type]string{}, used: map[string]reflect.Type{}}
	doc := map[string]any{"openapi": "3.1.0", "jsonSchemaDialect": "https://json-schema.org/draft/2020-12/schema", "info": map[string]any{"title": o.Title, "version": o.Version}, "paths": map[string]any{}, "components": map[string]any{"schemas": schemas.definitions, "securitySchemes": map[string]any{
		"bearerSession": map[string]any{"type": "http", "scheme": "bearer", "description": "Bearer session credential"},
		"apiToken":      map[string]any{"type": "http", "scheme": "bearer", "description": "Scoped API token"},
		"sessionCookie": map[string]any{"type": "apiKey", "in": "cookie", "name": "session"},
	}}}
	if len(o.Servers) > 0 {
		servers := make([]any, 0, len(o.Servers))
		for _, u := range o.Servers {
			servers = append(servers, map[string]any{"url": u})
		}
		doc["servers"] = servers
	}
	paths := doc["paths"].(map[string]any)
	tagSet := map[string]bool{}
	routes := append([]registeredRoute(nil), g.metadata...)
	sort.Slice(routes, func(i, j int) bool {
		if routes[i].Path == routes[j].Path {
			return routes[i].Method < routes[j].Method
		}
		return routes[i].Path < routes[j].Path
	})
	ids := map[string]bool{}
	for _, r := range routes {
		if r.Hidden {
			continue
		}
		if !openAPIMethodPattern.MatchString(r.Method) {
			return nil, fmt.Errorf("api: unsupported OpenAPI method %q", r.Method)
		}
		id := operationID(r.Name)
		if ids[id] {
			return nil, fmt.Errorf("api: duplicate operationId %q", id)
		}
		ids[id] = true
		op := map[string]any{"operationId": id, "responses": map[string]any{}}
		if r.Summary != "" {
			op["summary"] = r.Summary
		}
		if r.Description != "" {
			op["description"] = r.Description
		}
		tags := append([]string(nil), r.Tags...)
		if len(tags) == 0 {
			parts := strings.Split(strings.Trim(r.Name, ":"), ":")
			if len(parts) > 1 {
				tags = []string{parts[len(parts)-2]}
			}
		}
		sort.Strings(tags)
		if len(tags) > 0 {
			op["tags"] = tags
			for _, tag := range tags {
				tagSet[tag] = true
			}
		}
		params := make([]any, 0)
		pathNames := pathVars(r.Path)
		for _, name := range pathNames {
			schema := parameterSchema(r.PathType, "path", name, schemas)
			if override := r.ParameterSchemas[name]; override != nil {
				schema = override
			}
			params = append(params, map[string]any{"name": name, "in": "path", "required": true, "schema": schema})
		}
		seen := map[string]bool{}
		for _, name := range r.Parameters {
			seen[name] = true
		}
		for name := range r.ParameterSchemas {
			if !contains(pathNames, name) {
				seen[name] = true
			}
		}
		for _, name := range taggedNames(r.QueryType, "query") {
			seen[name] = true
		}
		names := make([]string, 0, len(seen))
		for name := range seen {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			schema := parameterSchema(r.QueryType, "query", name, schemas)
			if override := r.ParameterSchemas[name]; override != nil {
				schema = override
			}
			params = append(params, map[string]any{"name": name, "in": "query", "schema": schema, "required": tagRequired(r.QueryType, "query", name)})
		}
		if len(params) > 0 {
			op["parameters"] = params
		}
		if r.Request != nil {
			media := map[string]any{"schema": schemas.schema(r.Request)}
			if r.RequestExample != nil {
				media["example"] = r.RequestExample
			}
			op["requestBody"] = map[string]any{"required": true, "content": map[string]any{"application/json": media}}
		}
		responses := op["responses"].(map[string]any)
		status := 200
		if r.Method == "POST" {
			status = 201
		}
		if r.Method == "DELETE" && r.Response == nil {
			status = 204
		}
		success := map[string]any{"description": http.StatusText(status)}
		if r.Response != nil {
			media := map[string]any{"schema": schemas.schema(r.Response)}
			if r.ResponseExample != nil {
				media["example"] = r.ResponseExample
			}
			success["content"] = map[string]any{"application/json": media}
			if !r.writeOptions.OmitETag {
				success["headers"] = map[string]any{"ETag": map[string]any{"description": "Entity tag for conditional requests", "schema": map[string]any{"type": "string"}}}
			}
		}
		if r.Method == "GET" && contains(r.Parameters, "page") {
			headers, _ := success["headers"].(map[string]any)
			if headers == nil {
				headers = map[string]any{}
			}
			headers["Link"] = map[string]any{"description": "Pagination links when available", "schema": map[string]any{"type": "string"}}
			success["headers"] = headers
		}
		responses[strconv.Itoa(status)] = success
		errorCodes := map[int]bool{}
		for _, n := range r.Errors {
			errorCodes[n] = true
		}
		for _, n := range []int{400, 404, 405, 406, 409, 415, 422, 429} {
			errorCodes[n] = true
		}
		if !r.Public {
			errorCodes[401] = true
			errorCodes[403] = true
		}
		for n := range errorCodes {
			if n < 400 || n > 599 {
				continue
			}
			e := map[string]any{"description": http.StatusText(n), "content": map[string]any{"application/json": map[string]any{"schema": schemas.schema(reflect.TypeFor[Error]())}}}
			if n == 429 {
				e["headers"] = map[string]any{"Retry-After": map[string]any{"description": "Seconds until retry", "schema": map[string]any{"type": "integer"}}, "RateLimit-Limit": map[string]any{"description": "Request quota", "schema": map[string]any{"type": "integer"}}, "RateLimit-Remaining": map[string]any{"description": "Remaining quota", "schema": map[string]any{"type": "integer"}}, "RateLimit-Reset": map[string]any{"description": "Seconds until reset", "schema": map[string]any{"type": "integer"}}}
			}
			responses[strconv.Itoa(n)] = e
		}
		if r.Public {
			op["security"] = []any{}
		} else {
			sec := make([]any, 0)
			scopes := append([]string(nil), r.Scopes...)
			if len(scopes) == 0 && r.Permission != "" {
				scopes = []string{r.Permission}
			}
			sort.Strings(scopes)
			auth := r.Authenticators
			if len(auth) == 0 {
				auth = g.authenticators
			}
			for _, a := range auth {
				scheme := securityName(a.Scheme)
				if scheme != "" {
					sec = append(sec, map[string]any{scheme: []string{}})
					if scheme == "bearerSession" {
						sec = append(sec, map[string]any{"apiToken": []string{}})
					}
				}
			}
			if len(sec) == 0 {
				sec = []any{map[string]any{"bearerSession": []string{}}, map[string]any{"apiToken": []string{}}, map[string]any{"sessionCookie": []string{}}}
			}
			op["security"] = sec
			op["x-required-permission"] = r.Permission
			op["x-required-scopes"] = scopes
		}
		if r.Throttle != nil {
			op["x-rate-limit"] = map[string]any{"key": r.Throttle.Key, "limit": r.Throttle.Limit, "windowSeconds": r.Throttle.WindowSeconds}
		}
		item, ok := paths[r.Path].(map[string]any)
		if !ok {
			item = map[string]any{}
			paths[r.Path] = item
		}
		item[strings.ToLower(r.Method)] = op
	}
	tags := make([]any, 0, len(tagSet))
	names := make([]string, 0, len(tagSet))
	for name := range tagSet {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		tags = append(tags, map[string]any{"name": name})
	}
	if len(tags) > 0 {
		doc["tags"] = tags
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

func operationID(name string) string {
	return operationIDPattern.ReplaceAllString(name, "_")
}
func contains(ss []string, s string) bool {
	for _, v := range ss {
		if v == s {
			return true
		}
	}
	return false
}

var variablePattern = regexp.MustCompile(`\{([^{}]+)\}`)

func pathVars(path string) []string {
	m := variablePattern.FindAllStringSubmatch(path, -1)
	out := make([]string, 0, len(m))
	for _, v := range m {
		out = append(out, v[1])
	}
	return out
}
func securityName(s string) string {
	s = strings.ToLower(s)
	switch {
	case strings.Contains(s, "token"):
		return "apiToken"
	case strings.Contains(s, "cookie"):
		return "sessionCookie"
	case strings.Contains(s, "bearer"), strings.Contains(s, "session"):
		return "bearerSession"
	}
	return ""
}
func taggedNames(t reflect.Type, tag string) []string {
	if t == nil {
		return nil
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return nil
	}
	out := []string{}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if n := f.Tag.Get(tag); f.IsExported() && n != "" && n != "-" {
			out = append(out, n)
		}
	}
	return out
}
func parameterSchema(t reflect.Type, tag, name string, b *schemaBuilder) map[string]any {
	if t != nil {
		for t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		if t.Kind() == reflect.Struct {
			for i := 0; i < t.NumField(); i++ {
				f := t.Field(i)
				if f.Tag.Get(tag) == name {
					return b.inline(f.Type, f.Tag.Get("api"), false)
				}
			}
		}
	}
	return map[string]any{"type": "string"}
}
func tagRequired(t reflect.Type, tag, name string) bool {
	if t == nil {
		return false
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return false
	}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if f.Tag.Get(tag) == name {
			return strings.Contains(","+f.Tag.Get("api")+",", ",required,")
		}
	}
	return false
}

type schemaBuilder struct {
	definitions map[string]any
	names       map[reflect.Type]string
	used        map[string]reflect.Type
}

func (b *schemaBuilder) schema(t reflect.Type) map[string]any {
	if t == nil {
		return map[string]any{}
	}
	if t.Kind() == reflect.Pointer {
		s := b.schema(t.Elem())
		return map[string]any{"anyOf": []any{s, map[string]any{"type": "null"}}}
	}
	if t.Kind() == reflect.Struct && !specialType(t) {
		if name := b.names[t]; name != "" {
			return map[string]any{"$ref": "#/components/schemas/" + name}
		}
		name := t.Name()
		if name == "" {
			name = "Anonymous"
		}
		name = schemaNamePattern.ReplaceAllString(name, "_")
		if previous := b.used[name]; previous != nil && previous != t {
			sum := sha256.Sum256([]byte(t.PkgPath() + "." + t.String()))
			name = fmt.Sprintf("%s_%x", name, sum[:4])
		}
		b.used[name] = t
		b.names[t] = name
		b.definitions[name] = map[string]any{}
		properties := map[string]any{}
		required := []string{}
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if !f.IsExported() {
				continue
			}
			parts := strings.Split(f.Tag.Get("json"), ",")
			jsonName := parts[0]
			if jsonName == "-" {
				continue
			}
			if f.Anonymous && jsonName == "" {
				embedded := b.schema(f.Type)
				if ref, ok := embedded["$ref"].(string); ok {
					if obj, ok := b.definitions[strings.TrimPrefix(ref, "#/components/schemas/")].(map[string]any); ok {
						if p, ok := obj["properties"].(map[string]any); ok {
							for k, v := range p {
								properties[k] = v
							}
						}
						if req, ok := obj["required"].([]string); ok {
							required = append(required, req...)
						}
					}
				}
				continue
			}
			if jsonName == "" {
				jsonName = f.Name
			}
			optional := contains(parts, "omitempty") || contains(parts, "omitzero") || f.Type.Kind() == reflect.Pointer
			rule := f.Tag.Get("api")
			s := b.inline(f.Type, rule, true)
			if f.Tag.Get("readonly") == "true" {
				s["readOnly"] = true
			}
			if f.Tag.Get("writeonly") == "true" {
				s["writeOnly"] = true
			}
			properties[jsonName] = s
			if !optional || strings.Contains(","+rule+",", ",required,") {
				required = append(required, jsonName)
			}
		}
		sort.Strings(required)
		obj := map[string]any{"type": "object", "properties": properties}
		if len(required) > 0 {
			obj["required"] = required
		}
		b.definitions[name] = obj
		return map[string]any{"$ref": "#/components/schemas/" + name}
	}
	if t == reflect.TypeFor[time.Time]() || t == reflect.TypeFor[UTCTime]() {
		return map[string]any{"type": "string", "format": "date-time"}
	}
	if t == reflect.TypeFor[fields.UUID]() {
		return map[string]any{"type": "string", "format": "uuid"}
	}
	if t == reflect.TypeFor[fields.Decimal]() {
		return map[string]any{"type": "string", "pattern": `^-?[0-9]+(\.[0-9]+)?$`}
	}
	if t.PkgPath() == "github.com/cicadalabsmv/cicadel/pkg/fields" && strings.HasPrefix(t.Name(), "JSON[") {
		return b.schema(t.Field(0).Type)
	}
	switch t.Kind() {
	case reflect.String:
		return map[string]any{"type": "string"}
	case reflect.Bool:
		return map[string]any{"type": "boolean"}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return map[string]any{"type": "integer"}
	case reflect.Float32, reflect.Float64:
		return map[string]any{"type": "number"}
	case reflect.Slice, reflect.Array:
		return map[string]any{"type": "array", "items": b.schema(t.Elem())}
	case reflect.Map:
		return map[string]any{"type": "object", "additionalProperties": b.schema(t.Elem())}
	case reflect.Interface:
		return map[string]any{}
	}
	return map[string]any{"type": "string"}
}
func specialType(t reflect.Type) bool {
	return t == reflect.TypeFor[time.Time]() || t == reflect.TypeFor[UTCTime]() || t == reflect.TypeFor[fields.UUID]() || t == reflect.TypeFor[fields.Decimal]() || t.PkgPath() == "github.com/cicadalabsmv/cicadel/pkg/fields" && strings.HasPrefix(t.Name(), "JSON[")
}
func (b *schemaBuilder) inline(t reflect.Type, rules string, field bool) map[string]any {
	s := b.schema(t)
	if len(s) == 0 {
		s = map[string]any{}
	}
	kind := t.Kind()
	for kind == reflect.Pointer {
		t = t.Elem()
		kind = t.Kind()
	}
	for _, rule := range strings.Split(rules, ",") {
		switch {
		case rule == "email":
			s["format"] = "email"
		case rule == "url":
			s["format"] = "uri"
		case strings.HasPrefix(rule, "min=") || strings.HasPrefix(rule, "max="):
			n, e := strconv.ParseFloat(rule[4:], 64)
			if e != nil {
				continue
			}
			key := "minimum"
			if strings.HasPrefix(rule, "max=") {
				key = "maximum"
			}
			if kind == reflect.String {
				if key == "minimum" {
					key = "minLength"
				} else {
					key = "maxLength"
				}
				s[key] = int(n)
			} else if kind != reflect.Struct {
				s[key] = n
			}
		case strings.HasPrefix(rule, "pattern="):
			s["pattern"] = strings.TrimPrefix(rule, "pattern=")
		case strings.HasPrefix(rule, "oneof="):
			s["enum"] = strings.Split(strings.TrimPrefix(rule, "oneof="), "|")
		}
	}
	return s
}

// OpenAPIHandler serves the generated document and a script-free operation list.
// Mount it beneath the project's normal security middleware so CSP and other
// security headers remain in force.
func (g *Registry) OpenAPIHandler(o OpenAPIOptions) (http.Handler, error) {
	if o.DisableDocument {
		return http.NotFoundHandler(), nil
	}
	data, e := g.OpenAPI(o)
	if e != nil {
		return nil, e
	}
	prefix := o.Prefix
	if prefix == "" {
		prefix = "/api/"
	}
	prefix = strings.TrimSuffix(prefix, "/")
	sum := sha256.Sum256(data)
	etag := fmt.Sprintf("\"%x\"", sum[:])
	docPath := prefix + "/openapi.json"
	uiPath := prefix + "/docs/"
	var uiHTML []byte
	if o.EnableUI {
		uiHTML = renderOpenAPIDocsHTML(data)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != docPath && (!o.EnableUI || r.URL.Path != uiPath) {
			http.NotFound(w, r)
			return
		}
		if r.Method != "GET" && r.Method != "HEAD" {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", 405)
			return
		}
		if o.RequireAuthentication {
			authorized := false
			if _, ok := FromContext(r.Context()); ok {
				authorized = true
			}
			if !authorized {
				for _, authenticator := range g.authenticators {
					identity, err := authenticator.Authenticate(r)
					if err != nil {
						break
					}
					if identity != nil && identity.User != 0 {
						authorized = true
						break
					}
				}
			}
			if !authorized {
				w.Header().Set("WWW-Authenticate", "Bearer")
				_ = Fail(w, 401, "unauthorized", "Authentication required", nil)
				return
			}
		}
		w.Header().Set("Cache-Control", "private, max-age=300")
		w.Header().Set("ETag", etag)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(304)
			return
		}
		if r.URL.Path == docPath {
			w.Header().Set("Content-Type", "application/vnd.oai.openapi+json;version=3.1")
			if r.Method == "GET" {
				_, _ = w.Write(data)
			}
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.Method == "HEAD" {
			return
		}
		_, _ = w.Write(uiHTML)
	}), nil
}

func renderOpenAPIDocsHTML(data []byte) []byte {
	var d struct {
		Paths map[string]map[string]struct {
			Summary     string `json:"summary"`
			Description string `json:"description"`
			OperationID string `json:"operationId"`
		} `json:"paths"`
	}
	_ = json.Unmarshal(data, &d)
	var out bytes.Buffer
	out.WriteString("<!doctype html><html lang=\"en\"><meta charset=\"utf-8\"><title>API documentation</title><main><h1>API documentation</h1><ul>")
	paths := make([]string, 0, len(d.Paths))
	for p := range d.Paths {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		methods := make([]string, 0, len(d.Paths[p]))
		for m := range d.Paths[p] {
			methods = append(methods, m)
		}
		sort.Strings(methods)
		for _, m := range methods {
			v := d.Paths[p][m]
			fmt.Fprintf(&out, "<li><strong>%s</strong> <code>%s</code> %s</li>", html.EscapeString(strings.ToUpper(m)), html.EscapeString(p), html.EscapeString(v.Summary))
		}
	}
	out.WriteString("</ul></main></html>")
	return out.Bytes()
}

package apptest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/mail"
	"net/url"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// APIError is the stable error envelope returned by api.Boundary.
type APIError struct {
	Code    string            `json:"code"`
	Message string            `json:"message"`
	Fields  map[string]string `json:"fields,omitempty"`
}

// JSONResult keeps the raw response for status, header and schema assertions.
type JSONResult[T any] struct {
	*Response
	Value T
	Error *APIError
}

// JSONRequest sends a typed JSON body and decodes one typed response. On an
// error status it decodes the API error envelope, including field errors.
func JSONRequest[T any](t testing.TB, c *Client, method, path string, body any, headers http.Header) JSONResult[T] {
	t.Helper()
	if headers == nil {
		headers = make(http.Header)
	}
	var input *bytes.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		input = bytes.NewReader(data)
		headers = headers.Clone()
		headers.Set("Content-Type", "application/json")
	} else {
		input = bytes.NewReader(nil)
	}
	res := c.Request(t, method, path, input, headers)
	result := JSONResult[T]{Response: res}
	if len(res.Body) == 0 {
		return result
	}
	if res.HTTP.StatusCode >= 400 {
		var e APIError
		res.DecodeJSON(t, &e)
		result.Error = &e
	} else {
		res.DecodeJSON(t, &result.Value)
	}
	return result
}

// BearerHeaders creates per-request authorization headers without storing a
// credential on the shared client.
func BearerHeaders(token string) http.Header {
	return http.Header{"Authorization": {"Bearer " + token}}
}

// JSONWithCSRF reads a token from a page in this client's cookie session and
// submits JSON with the Origin and CSRF headers required by browser sessions.
func JSONWithCSRF[T any](t testing.TB, c *Client, page, method, path string, body any) JSONResult[T] {
	t.Helper()
	h := http.Header{"Origin": {"https://testserver"}, "X-Csrf-Token": {c.CSRFToken(t, page)}}
	return JSONRequest[T](t, c, method, path, body, h)
}

// WalkPages collects bounded page-number list results until the reported total
// is reached. It preserves other query parameters such as filters and size.
func WalkPages[T any](t testing.TB, c *Client, path string, headers http.Header) []T {
	t.Helper()
	u, err := url.Parse(path)
	if err != nil {
		t.Fatal(err)
	}
	var all []T
	for page := 1; page <= 1000; page++ {
		q := u.Query()
		q.Set("page", strconv.Itoa(page))
		u.RawQuery = q.Encode()
		var payload struct {
			Results []T `json:"results"`
			Total   int `json:"total"`
		}
		res := JSONRequest[json.RawMessage](t, c, "GET", u.String(), nil, headers)
		res.Status(t, 200)
		if err := json.Unmarshal(res.Body, &payload); err != nil {
			t.Fatal(err)
		}
		all = append(all, payload.Results...)
		if len(all) >= payload.Total {
			return all
		}
		if len(payload.Results) == 0 {
			t.Fatalf("page %d made no progress", page)
		}
	}
	t.Fatal("page walk exceeded 1000 requests")
	return nil
}

// WalkCursors collects cursor list results until next_cursor is empty.
func WalkCursors[T any](t testing.TB, c *Client, path string, headers http.Header) []T {
	t.Helper()
	u, err := url.Parse(path)
	if err != nil {
		t.Fatal(err)
	}
	var all []T
	seen := map[string]bool{}
	q := u.Query()
	q.Set("cursor", "")
	for page := 0; page < 1000; page++ {
		u.RawQuery = q.Encode()
		res := JSONRequest[json.RawMessage](t, c, "GET", u.String(), nil, headers)
		res.Status(t, 200)
		var payload struct {
			Results    []T    `json:"results"`
			NextCursor string `json:"next_cursor"`
		}
		if err := json.Unmarshal(res.Body, &payload); err != nil {
			t.Fatal(err)
		}
		all = append(all, payload.Results...)
		if payload.NextCursor == "" {
			return all
		}
		if seen[payload.NextCursor] || len(payload.Results) == 0 {
			t.Fatal("cursor walk made no progress")
		}
		seen[payload.NextCursor] = true
		q.Set("cursor", payload.NextCursor)
	}
	t.Fatal("cursor walk exceeded 1000 requests")
	return nil
}

// CheckOpenAPIResponse validates one real response against an operation's
// declared status and JSON schema. It returns an error for negative assertions.
func CheckOpenAPIResponse(document []byte, method, path string, res *Response) error {
	var doc map[string]any
	if err := json.Unmarshal(document, &doc); err != nil {
		return err
	}
	paths, _ := doc["paths"].(map[string]any)
	item, _ := paths[path].(map[string]any)
	op, _ := item[strings.ToLower(method)].(map[string]any)
	if op == nil {
		return fmt.Errorf("operation %s %s not declared", method, path)
	}
	responses, _ := op["responses"].(map[string]any)
	decl, _ := responses[strconv.Itoa(res.HTTP.StatusCode)].(map[string]any)
	if decl == nil {
		return fmt.Errorf("status %d not declared", res.HTTP.StatusCode)
	}
	content, _ := decl["content"].(map[string]any)
	media, _ := content["application/json"].(map[string]any)
	if media == nil {
		if len(res.Body) > 0 {
			return fmt.Errorf("response body not declared")
		}
		return nil
	}
	var value any
	if err := json.Unmarshal(res.Body, &value); err != nil {
		return err
	}
	schema, _ := media["schema"].(map[string]any)
	return checkSchema(doc, schema, value, "$")
}

func checkSchema(doc, schema map[string]any, value any, at string) error {
	if ref, ok := schema["$ref"].(string); ok {
		const prefix = "#/components/schemas/"
		if !strings.HasPrefix(ref, prefix) {
			return fmt.Errorf("%s: unsupported ref %s", at, ref)
		}
		components, _ := doc["components"].(map[string]any)
		definitions, _ := components["schemas"].(map[string]any)
		schema, _ = definitions[strings.TrimPrefix(ref, prefix)].(map[string]any)
		if schema == nil {
			return fmt.Errorf("%s: missing schema %s", at, ref)
		}
	}
	if value == nil {
		if schema["type"] == "null" {
			return nil
		}
		if choices, ok := schema["type"].([]any); ok {
			for _, v := range choices {
				if v == "null" {
					return nil
				}
			}
		}
		return fmt.Errorf("%s: unexpected null", at)
	}
	if variants, ok := schema["anyOf"].([]any); ok {
		for _, v := range variants {
			s, _ := v.(map[string]any)
			if checkSchema(doc, s, value, at) == nil {
				return nil
			}
		}
		return fmt.Errorf("%s: no matching schema", at)
	}
	typ, _ := schema["type"].(string)
	switch typ {
	case "object":
		obj, ok := value.(map[string]any)
		if !ok {
			return fmt.Errorf("%s: expected object", at)
		}
		props, _ := schema["properties"].(map[string]any)
		if required, ok := schema["required"].([]any); ok {
			for _, v := range required {
				name, _ := v.(string)
				if _, exists := obj[name]; !exists {
					return fmt.Errorf("%s: missing %s", at, name)
				}
			}
		}
		for name, v := range obj {
			sub, exists := props[name]
			if !exists {
				if schema["additionalProperties"] == false {
					return fmt.Errorf("%s: undeclared %s", at, name)
				}
				if child, ok := schema["additionalProperties"].(map[string]any); ok {
					if err := checkSchema(doc, child, v, at+"."+name); err != nil {
						return err
					}
				}
				continue
			}
			child, _ := sub.(map[string]any)
			if err := checkSchema(doc, child, v, at+"."+name); err != nil {
				return err
			}
		}
	case "array":
		items, ok := value.([]any)
		if !ok {
			return fmt.Errorf("%s: expected array", at)
		}
		child, _ := schema["items"].(map[string]any)
		for i, v := range items {
			if err := checkSchema(doc, child, v, fmt.Sprintf("%s[%d]", at, i)); err != nil {
				return err
			}
		}
	case "string":
		str, ok := value.(string)
		if !ok {
			return fmt.Errorf("%s: expected string", at)
		}
		switch schema["format"] {
		case "date-time":
			if _, err := time.Parse(time.RFC3339Nano, str); err != nil {
				return fmt.Errorf("%s: invalid date-time", at)
			}
		case "uuid":
			if match, _ := regexp.MatchString(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`, str); !match {
				return fmt.Errorf("%s: invalid uuid", at)
			}
		case "email":
			address, err := mail.ParseAddress(str)
			if err != nil || address.Address != str {
				return fmt.Errorf("%s: invalid email", at)
			}
		case "uri":
			u, err := url.ParseRequestURI(str)
			if err != nil || u.Scheme == "" {
				return fmt.Errorf("%s: invalid URI", at)
			}
		}
		if raw, ok := schema["pattern"].(string); ok {
			matched, err := regexp.MatchString(raw, str)
			if err != nil || !matched {
				return fmt.Errorf("%s: pattern mismatch", at)
			}
		}
		if min, ok := schema["minLength"].(float64); ok && len([]rune(str)) < int(min) {
			return fmt.Errorf("%s: too short", at)
		}
		if max, ok := schema["maxLength"].(float64); ok && len([]rune(str)) > int(max) {
			return fmt.Errorf("%s: too long", at)
		}
	case "integer", "number":
		if _, ok := value.(float64); !ok {
			return fmt.Errorf("%s: expected number", at)
		}
		if typ == "integer" && value.(float64) != float64(int64(value.(float64))) {
			return fmt.Errorf("%s: expected integer", at)
		}
		if min, ok := schema["minimum"].(float64); ok && value.(float64) < min {
			return fmt.Errorf("%s: below minimum", at)
		}
		if max, ok := schema["maximum"].(float64); ok && value.(float64) > max {
			return fmt.Errorf("%s: above maximum", at)
		}
	case "boolean":
		if _, ok := value.(bool); !ok {
			return fmt.Errorf("%s: expected boolean", at)
		}
	}
	if choices, ok := schema["enum"].([]any); ok {
		for _, choice := range choices {
			if reflect.DeepEqual(choice, value) {
				return nil
			}
		}
		return fmt.Errorf("%s: value outside enum", at)
	}
	return nil
}

// OpenAPISchema reports assertion failures through the testing interface.
func (r *Response) OpenAPISchema(t testing.TB, document []byte, method, path string) *Response {
	t.Helper()
	if err := CheckOpenAPIResponse(document, method, path, r); err != nil {
		t.Errorf("OpenAPI response: %v", err)
	}
	return r
}

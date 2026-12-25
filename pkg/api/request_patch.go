package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"reflect"
)

// decodePatchRequest validates supplied fields while permitting omitted fields
// whose create/PUT contract marks them required. Apply decides how to merge.
func decodePatchRequest[T any](r *http.Request) (T, error) {
	var out T
	buf, e := readLimitedJSONBody(r, MaxBodyBytes)
	if e != nil {
		return out, e
	}
	defer releaseReadBuf(buf)
	raw := buf.Bytes()
	if e = decodeLimitedBytes(raw, &out); e != nil {
		return out, e
	}
	v := reflect.ValueOf(out)
	if v.Kind() != reflect.Struct {
		return out, nil
	}
	present, e := topLevelJSONKeys(raw)
	if e != nil {
		return out, &RequestError{Status: 400, Code: "invalid_json", Message: "Invalid JSON body"}
	}
	meta := getStructMeta(v.Type())
	var invalid map[string]string
	for i := range meta.fields {
		f := &meta.fields[i]
		if len(f.rules) == 0 {
			continue
		}
		if _, ok := present[f.jsonName]; !ok {
			continue
		}
		if msg := checkCompiledRules(v.Field(f.index), f.rules, f.required); msg != "" {
			if invalid == nil {
				invalid = make(map[string]string, 2)
			}
			invalid[f.jsonName] = msg
		}
	}
	if len(invalid) > 0 {
		return out, &RequestError{Status: 422, Code: "validation_error", Message: "Validation failed", Fields: invalid}
	}
	return out, nil
}

// topLevelJSONKeys extracts the set of top-level keys from an already-validated
// JSON object without allocating json.RawMessage slices for values.
func topLevelJSONKeys(raw []byte) (map[string]struct{}, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, &json.SyntaxError{}
	}
	keys := make(map[string]struct{}, 4)
	for dec.More() {
		kTok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := kTok.(string)
		if !ok {
			return nil, &json.SyntaxError{}
		}
		keys[key] = struct{}{}
		if err := skipJSONValue(dec); err != nil {
			return nil, err
		}
	}
	return keys, nil
}

func skipJSONValue(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	d, ok := tok.(json.Delim)
	if !ok || (d != '{' && d != '[') {
		return nil
	}
	depth := 1
	for depth > 0 {
		t, err := dec.Token()
		if err != nil {
			return err
		}
		if delim, ok := t.(json.Delim); ok {
			switch delim {
			case '{', '[':
				depth++
			case '}', ']':
				depth--
			}
		}
	}
	return nil
}

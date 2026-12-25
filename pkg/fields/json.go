package fields

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
)

// JSON stores a typed Go value as a PostgreSQL jsonb document. Data is encoded
// with encoding/json, so struct tags apply. SQL NULL scans as the zero value of
// T; use *JSON[T] to keep NULL distinct. A nil map or slice is stored as the
// JSON document null, not SQL NULL.
type JSON[T any] struct {
	Data T
}

// NewJSON wraps v.
func NewJSON[T any](v T) JSON[T] { return JSON[T]{Data: v} }

// GormDataType reports PostgreSQL jsonb.
func (JSON[T]) GormDataType() string { return "jsonb" }

// Value encodes Data as JSON text.
func (j JSON[T]) Value() (driver.Value, error) {
	b, err := json.Marshal(j.Data)
	if err != nil {
		return nil, fmt.Errorf("fields: encode JSON: %w", err)
	}
	return string(b), nil
}

// Scan decodes a json or jsonb document into a fresh T.
func (j *JSON[T]) Scan(src any) error {
	var data []byte
	switch v := src.(type) {
	case nil:
		var zero T
		j.Data = zero
		return nil
	case []byte:
		data = v
	case string:
		data = []byte(v)
	default:
		return fmt.Errorf("fields: cannot scan %T into JSON", src)
	}
	var decoded T
	if err := json.Unmarshal(data, &decoded); err != nil {
		return fmt.Errorf("fields: decode JSON: %w", err)
	}
	j.Data = decoded
	return nil
}

// MarshalJSON encodes Data directly, so API responses do not see the wrapper.
func (j JSON[T]) MarshalJSON() ([]byte, error) { return json.Marshal(j.Data) }

// UnmarshalJSON decodes directly into Data.
func (j *JSON[T]) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &j.Data) }

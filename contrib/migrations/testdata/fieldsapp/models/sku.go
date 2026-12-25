package models

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"regexp"
)

// SKU is a worked application field. Its wire form is the canonical uppercase
// code, while PostgreSQL stores it in a text column.
type SKU string

var skuPattern = regexp.MustCompile(`^[A-Z][A-Z0-9-]{0,31}$`)

func ParseSKU(s string) (SKU, error) {
	if !skuPattern.MatchString(s) {
		return "", fmt.Errorf("invalid SKU")
	}
	return SKU(s), nil
}

func (SKU) GormDataType() string { return "sku" }
func (s SKU) String() string     { return string(s) }
func (s SKU) Value() (driver.Value, error) {
	if _, err := ParseSKU(string(s)); err != nil {
		return nil, err
	}
	return string(s), nil
}
func (s *SKU) Scan(value any) error {
	var raw string
	switch v := value.(type) {
	case string:
		raw = v
	case []byte:
		raw = string(v)
	default:
		return fmt.Errorf("cannot scan SKU from %T", value)
	}
	parsed, err := ParseSKU(raw)
	if err == nil {
		*s = parsed
	}
	return err
}
func (s SKU) MarshalJSON() ([]byte, error) { return json.Marshal(string(s)) }
func (s *SKU) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	parsed, err := ParseSKU(raw)
	if err == nil {
		*s = parsed
	}
	return err
}

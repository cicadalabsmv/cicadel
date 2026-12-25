package admin

import "testing"

type displaySKU string

func (s displaySKU) String() string { return string(s) }

func TestCustomFieldDisplay(t *testing.T) {
	if got := displayValue(displaySKU("A-123")); got != "A-123" {
		t.Fatal(got)
	}
	if got := displayValue((*displaySKU)(nil)); got != "" {
		t.Fatal(got)
	}
}

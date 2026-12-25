package ui

import (
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/a-h/templ"
	templruntime "github.com/a-h/templ/runtime"
)

type namedText string
type stringerText string
type errorText string
type formattedText string

func (s stringerText) String() string                 { return "<" + string(s) + ">" }
func (s errorText) Error() string                     { return "error: " + string(s) }
func (s formattedText) Format(f fmt.State, verb rune) { fmt.Fprintf(f, "format: %s", string(s)) }

func TestExpressionParity(t *testing.T) {
	const input = `<b title="A&B">'</b>`
	checkExpression(t, input)
	checkExpression(t, namedText(input))
	checkExpression(t, stringerText(input))
	checkExpression(t, errorText(input))
	checkExpression(t, formattedText(input))
	checkExpression(t, true)
	checkExpression(t, -42)
	checkExpression(t, uintptr(17))
	checkExpression(t, 3.25)
	checkExpression(t, 1+2i)
	checkAttribute(t, templ.ComponentScript{Call: "show()"})
}

func checkExpression[T stringable](t *testing.T, v T) {
	t.Helper()
	got, err := JoinStringErrs(v)
	want, _ := templ.JoinStringErrs(v)
	if err != nil || got != want {
		t.Errorf("text %T returned %q, %v, want %q", v, got, err, want)
	}
	checkAttribute(t, v)
}

func checkAttribute[T attributeValue](t *testing.T, v T) {
	t.Helper()
	got, err := NewAttributeExpression(v).Resolve(t.Context())
	want, _ := templruntime.NewAttributeExpression(v).Resolve(t.Context())
	if err != nil || got != want {
		t.Errorf("attribute %T returned %q, %v, want %q", v, got, err, want)
	}
}

func TestExpressionErrors(t *testing.T) {
	first, second := errors.New("one"), errors.New("two")
	for _, errs := range [][]error{{nil}, {first}, {first, nil, second}} {
		text, textErr := JoinStringErrs(stringerText("a"), errs...)
		attr, attrErr := NewAttributeExpression("<a>", errs...).Resolve(t.Context())
		wantAttr := "&lt;a&gt;"
		want := errors.Join(errs...)
		if want != nil {
			wantAttr = ""
		}
		if text != "<a>" || attr != wantAttr {
			t.Errorf("errors %v: got text %q and attribute %q", errs, text, attr)
		}
		for _, got := range []error{textErr, attrErr} {
			if !reflect.DeepEqual(got, want) {
				t.Errorf("got error %v, want %v", got, want)
			}
		}
	}
}

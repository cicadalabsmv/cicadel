package ui

import (
	"context"
	"reflect"

	"github.com/a-h/templ"
	templruntime "github.com/a-h/templ/runtime"
)

// Match templ's unexported stringable constraint. In particular, a Stringer
// must still have one of these underlying types to be a text expression.
type stringable interface {
	~int | ~int8 | ~int16 | ~int32 | ~int64 |
		~uint | ~uint8 | ~uint16 | ~uint32 | ~uint64 | ~uintptr |
		~float32 | ~float64 | ~complex64 | ~complex128 | ~string | ~bool
}

func plainString[T any](v T) (string, bool) {
	if s, ok := any(v).(string); ok {
		return s, true
	}
	// Named strings can customize fmt.Sprint via Format, Error or String.
	// Leave all types with exported methods to templ.
	if t := reflect.TypeFor[T](); t.Kind() == reflect.String && t.NumMethod() == 0 {
		return reflect.ValueOf(v).String(), true
	}
	return "", false
}

// JoinStringErrs is the compiler target for text expressions. Generated code
// still escapes the result with templ.EscapeString.
func JoinStringErrs[T stringable](v T, errs ...error) (string, error) {
	if len(errs) == 0 {
		if s, ok := plainString(v); ok {
			return s, nil
		}
	}
	return templ.JoinStringErrs(v, errs...)
}

type attributeValue interface {
	stringable | templ.ComponentScript
}

type attributeExpression[T attributeValue] templruntime.AttributeExpression[T]

// NewAttributeExpression is the compiler target for ordinary attributes.
// URL, srcset and other specialized contexts keep templ's own resolvers.
func NewAttributeExpression[T attributeValue](v T, errs ...error) attributeExpression[T] {
	if len(errs) == 0 {
		return attributeExpression[T]{Value: v}
	}
	return attributeExpression[T](templruntime.NewAttributeExpression(v, errs...))
}

func (e attributeExpression[T]) Resolve(ctx context.Context) (string, error) {
	if e.Err == nil {
		if s, ok := plainString(e.Value); ok {
			return templ.EscapeString(s), nil
		}
	}
	return templruntime.AttributeExpression[T](e).Resolve(ctx)
}

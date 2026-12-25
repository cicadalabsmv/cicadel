package model

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/url"
	"reflect"
	"strconv"
)

// ErrConflict means the submitted revision is stale. Reload current data and
// deliberately reapply edits; never silently retry with a newer revision.
var ErrConflict = errors.New("record changed since this form was loaded")

func isVersionFieldType(t reflect.Type) bool {
	return t == reflect.TypeFor[int64]() || t == reflect.TypeFor[int]()
}

func (f *Form[T]) versionInt64(ctx context.Context, item *T) int64 {
	v, _ := f.version.ValueOf(ctx, reflect.ValueOf(item))
	switch n := v.(type) {
	case int64:
		return n
	case int:
		return int64(n)
	default:
		panic(fmt.Sprintf("unsupported version field type %T", v))
	}
}

// Version returns the revision token to render as a hidden _version input.
func (f *Form[T]) Version(ctx context.Context, item *T) string {
	if f.version == nil {
		return ""
	}
	return strconv.FormatInt(f.versionInt64(ctx, item), 10)
}

func parseVersion(values url.Values) (int64, error) {
	raw := values["_version"]
	if len(raw) != 1 {
		return 0, Errors{"_version": "A revision is required. Reload this form."}
	}
	n, err := strconv.ParseInt(raw[0], 10, 64)
	if err != nil || n < 1 || strconv.FormatInt(n, 10) != raw[0] {
		return 0, Errors{"_version": "Invalid revision. Reload this form."}
	}
	return n, nil
}

func checkVersion(current, submitted int64) error {
	if submitted != current {
		return ErrConflict
	}
	return nil
}

// CheckVersion validates a submitted revision against a locked model. It is also
// used by formset deletion; callers must hold the row lock until their write.
func (f *Form[T]) CheckVersion(ctx context.Context, item *T, values url.Values) error {
	if f.version == nil {
		return nil
	}
	n, err := parseVersion(values)
	if err != nil {
		return err
	}
	return checkVersion(f.versionInt64(ctx, item), n)
}

// CheckVersion checks the bound revision against a locked row before a batch
// starts writing. Updates reuse the validated token, but always compare it to
// the current row so reusing a Bound cannot bypass conflict detection.
func (b *Bound[T]) CheckVersion(ctx context.Context, item *T) error {
	if b.form.version == nil {
		return nil
	}
	return b.checkVersion(b.form.versionInt64(ctx, item))
}

func (b *Bound[T]) checkVersion(current int64) error {
	submitted := b.checkedVersion.Load()
	if submitted == 0 {
		n, err := parseVersion(b.values)
		if err != nil {
			return err
		}
		submitted = n
		b.checkedVersion.Store(n)
	}
	return checkVersion(current, submitted)
}

func (f *Form[T]) advanceInt64(ctx context.Context, item *T, previous int64, creating, checkHookMutation bool) error {
	if checkHookMutation && f.versionInt64(ctx, item) != previous {
		return fmt.Errorf("save hook changed the revision")
	}
	n := previous
	if creating {
		n = 0
	}
	if f.version.FieldType == reflect.TypeFor[int]() {
		if n == math.MaxInt {
			return fmt.Errorf("revision exhausted")
		}
		return f.version.Set(ctx, reflect.ValueOf(item), int(n+1))
	}
	if n == math.MaxInt64 {
		return fmt.Errorf("revision exhausted")
	}
	return f.version.Set(ctx, reflect.ValueOf(item), n+1)
}

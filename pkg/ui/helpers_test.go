package ui_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/ui"
)

func TestHelperRegistry(t *testing.T) {
	helper := ui.NewHelper[string, string]("greeting", "text")
	missing := ui.NewHelper[string, string]("greeting", "text")
	boom := errors.New("helper failed")
	export := helper.Export(func(ctx context.Context, input string) (string, error) {
		if input == "fail" {
			return "", boom
		}
		return fmt.Sprint(ctx.Value(contextKey{}), ":", input), nil
	})
	for _, tc := range []struct {
		name string
		apps []ui.HelperApp
	}{
		{"wrong owner", []ui.HelperApp{{Name: "other", Helpers: []ui.HelperExport{export}}}},
		{"nil function", []ui.HelperApp{{Name: "greeting", Helpers: []ui.HelperExport{helper.Export(nil)}}}},
		{"duplicate", []ui.HelperApp{{Name: "greeting", Helpers: []ui.HelperExport{export, missing.Export(func(context.Context, string) (string, error) { return "", nil })}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ui.NewHelperRegistry(tc.apps); err == nil {
				t.Fatal("invalid export accepted")
			}
		})
	}
	r, err := ui.NewHelperRegistry([]ui.HelperApp{{Name: "greeting", Helpers: []ui.HelperExport{export}}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := ui.WithHelperRegistry(context.Background(), r)
	if _, err := missing.Call(ctx, "x"); err == nil {
		t.Fatal("different declaration was accepted")
	}
	if _, err := helper.Call(context.Background(), "x"); err == nil {
		t.Fatal("missing registry accepted")
	}
	if _, err := helper.Call(ctx, "fail"); !errors.Is(err, boom) {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := helper.Call(cancelled, "x"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Go(func() {
			value, err := helper.Call(context.WithValue(ctx, contextKey{}, i), "x")
			if err != nil || value != fmt.Sprintf("%d:x", i) {
				t.Errorf("%q %v", value, err)
			}
		})
	}
	wg.Wait()
}

type contextKey struct{}

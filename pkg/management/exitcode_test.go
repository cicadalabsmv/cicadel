package management

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/ui"
)

func TestExitCodeNeverReportsSuccessForErrors(t *testing.T) {
	for name, c := range map[string]struct {
		err  error
		want int
	}{
		"nil":                      {nil, 0},
		"plain":                    {errors.New("x"), 1},
		"diagnostic without cause": {&ui.Diagnostic{Code: "UI_TYPE", Message: "bad"}, 1},
		"diagnostic with usage":    {&ui.Diagnostic{Code: "X", Cause: UsageError{errors.New("u")}}, 2},
		"wrapped usage":            {fmt.Errorf("run: %w", UsageError{errors.New("u")}), 2},
		"joined usage":             {errors.Join(UsageError{errors.New("u")}), 2},
		"joined failure":           {errors.Join(UsageError{errors.New("u")}, errors.New("x")), 1},
		"joined help only":         {errors.Join(flag.ErrHelp, nil), 0},
		"joined help and failure":  {errors.Join(flag.ErrHelp, errors.New("x")), 1},
		"canceled":                 {fmt.Errorf("stop: %w", context.Canceled), 130},
	} {
		if got := ExitCode(c.err); got != c.want {
			t.Errorf("%s: %d, want %d", name, got, c.want)
		}
	}
}

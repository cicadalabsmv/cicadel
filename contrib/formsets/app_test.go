package formsets

import (
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"testing"
)

func TestPackageLifecycle(t *testing.T) {
	apptest.Check(t, func() []cicadel.App { return []cicadel.App{App()} })
}

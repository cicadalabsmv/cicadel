package settings

import "github.com/cicadalabsmv/cicadel/pkg/settings"

func Load() (settings.Settings, error) { s := settings.Defaults(); return settings.Load(s) }

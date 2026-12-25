// Package formsets provides bounded collections of model forms and atomic
// related-object editing. It owns no database tables or HTTP routes.
package formsets

import "github.com/cicadalabsmv/cicadel"

// App records this core battery in the standard installed-app inventory.
// Its APIs are usable directly; registration never changes application data.
func App() cicadel.App {
	return cicadel.App{Name: "formsets", Manifest: &cicadel.Manifest{Module: modulePath, Version: moduleVersion(), API: cicadel.AppAPIVersion, Providers: []string{"postgres", "sqlite"}}}
}

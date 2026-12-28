package project

import (
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"gorm.io/gorm"
)

func RootURLs(db *gorm.DB) cicadel.App {
	pool, _ := db.DB()
	return cicadel.App{
		Name: "health",
		Routes: []urls.Route{
			urls.InternalRoute(urls.Path("GET", "/health/live", "health:live", cicadel.Health(nil)), "process liveness probe"),
			urls.InternalRoute(urls.Path("GET", "/health/ready", "health:ready", cicadel.Health(pool.PingContext)), "database readiness probe"),
		},
	}
}

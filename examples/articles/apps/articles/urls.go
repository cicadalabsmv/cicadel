package articles

import "github.com/cicadalabsmv/cicadel/pkg/urls"

func (v *Views) URLs() []urls.Route {
	return []urls.Route{
		urls.Path("GET", "/", "articles:list", v.List), urls.Path("GET", "/articles/{id}", "articles:detail", v.Detail),
		urls.Path("GET", "/api/articles", "articles:api", v.API),
		urls.Path("GET", "/login", "login", v.Login), urls.Path("POST", "/login", "login:submit", v.Login),
		urls.Path("POST", "/logout", "logout", v.Logout),
		urls.Path("GET", "/articles/new", "articles:new", v.Edit), urls.Path("POST", "/articles/new", "articles:create", v.Edit),
		urls.Path("GET", "/articles/{id}/edit", "articles:edit", v.Edit), urls.Path("POST", "/articles/{id}/edit", "articles:update", v.Edit),
	}
}

package postgres

import (
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5"
)

func databaseDSN(cfg *pgx.ConnConfig, name string) string {
	original := cfg.ConnString()
	if strings.HasPrefix(original, "postgres://") || strings.HasPrefix(original, "postgresql://") {
		u, _ := url.Parse(original)
		u.Path = "/" + name
		u.RawPath = ""
		q := u.Query()
		// pgx permits dbname in the query to override the path.
		q.Del("dbname")
		q.Del("database")
		u.RawQuery = q.Encode()
		return u.String()
	}
	return original + " dbname='" + name + "'"
}

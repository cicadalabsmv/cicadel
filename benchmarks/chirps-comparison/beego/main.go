package main

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/beego/beego/v2/client/orm"
	"github.com/beego/beego/v2/core/logs"
	"github.com/beego/beego/v2/server/web"
	_ "github.com/lib/pq"
)

const (
	defaultPort         = "18082"
	defaultHost         = "127.0.0.1"
	defaultDatabaseURL  = "postgres://postgres@127.0.0.1:5432/bench_chirps?sslmode=disable"
	defaultMaxOpenConns = 50
	defaultMaxIdleConns = 50
	defaultPageSize     = 20
	maxPageSize         = 100
)

// Author maps to the existing PostgreSQL authors table.
type Author struct {
	ID        int64     `orm:"pk;auto;column(id)"`
	Name      string    `orm:"column(name)"`
	Username  string    `orm:"column(username);unique"`
	CreatedAt time.Time `orm:"column(created_at)"`
}

func (Author) TableName() string {
	return "authors"
}

// Chirp maps to the existing PostgreSQL chirps table.
type Chirp struct {
	ID        int64     `orm:"pk;auto;column(id)"`
	Author    *Author   `orm:"rel(fk);column(author_id)"`
	Body      string    `orm:"column(body)"`
	CreatedAt time.Time `orm:"column(created_at)"`
	UpdatedAt time.Time `orm:"column(updated_at)"`
}

func (Chirp) TableName() string {
	return "chirps"
}

// AuthorOutput is the projected JSON DTO for nested authors.
type AuthorOutput struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Username string `json:"username"`
}

// ChirpOutput is the projected JSON DTO returned by list and detail endpoints.
type ChirpOutput struct {
	ID        int64        `json:"id"`
	Body      string       `json:"body"`
	Author    AuthorOutput `json:"author"`
	CreatedAt time.Time    `json:"created_at"`
	UpdatedAt time.Time    `json:"updated_at"`
}

// PageMeta matches Cicadel's offset pagination metadata shape.
type PageMeta struct {
	Limit  int `json:"limit"`
	Offset int `json:"offset"`
}

// ListEnvelope matches Cicadel's paginated list response shape.
type ListEnvelope struct {
	Results []ChirpOutput `json:"results"`
	Page    PageMeta      `json:"page"`
	Total   int64         `json:"total"`
}

// APIError matches Cicadel's JSON error envelope.
type APIError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// ChirpController handles read-only Chirps JSON endpoints using Beego v2 web + ORM.
type ChirpController struct {
	web.Controller
}

func projectChirp(c Chirp) ChirpOutput {
	var author AuthorOutput
	if c.Author != nil {
		author = AuthorOutput{
			ID:       c.Author.ID,
			Name:     c.Author.Name,
			Username: c.Author.Username,
		}
	}
	return ChirpOutput{
		ID:        c.ID,
		Body:      c.Body,
		Author:    author,
		CreatedAt: c.CreatedAt.UTC(),
		UpdatedAt: c.UpdatedAt.UTC(),
	}
}

func (c *ChirpController) writeJSON(status int, payload any) {
	c.Ctx.Output.SetStatus(status)
	c.Data["json"] = payload
	_ = c.ServeJSON()
}

func (c *ChirpController) writeError(status int, code, message string) {
	c.writeJSON(status, APIError{
		Code:    code,
		Message: message,
	})
}

// List handles GET /api/v1/chirps/ with offset pagination (?page=N&size=20&order=-id).
func (c *ChirpController) List() {
	page := 1
	if rawPage := c.Ctx.Input.Query("page"); rawPage != "" {
		n, err := strconv.Atoi(rawPage)
		if err != nil || n < 1 || strconv.Itoa(n) != rawPage {
			c.writeError(http.StatusBadRequest, "invalid_parameters", "Invalid page")
			return
		}
		page = n
	}

	size := defaultPageSize
	if rawSize := c.Ctx.Input.Query("size"); rawSize != "" {
		n, err := strconv.Atoi(rawSize)
		if err != nil || n < 1 || n > maxPageSize || strconv.Itoa(n) != rawSize {
			c.writeError(http.StatusBadRequest, "invalid_parameters", "Invalid size")
			return
		}
		size = n
	}

	orderCols := []string{"id"}
	if rawOrder := c.Ctx.Input.Query("order"); rawOrder != "" {
		switch rawOrder {
		case "id":
			orderCols = []string{"id"}
		case "-id":
			orderCols = []string{"-id"}
		case "created_at":
			orderCols = []string{"created_at", "id"}
		case "-created_at":
			orderCols = []string{"-created_at", "-id"}
		default:
			c.writeError(http.StatusBadRequest, "invalid_parameters", "Unknown ordering")
			return
		}
	}

	offset := (page - 1) * size
	ctx := c.Ctx.Request.Context()
	o := orm.NewOrm()

	total, err := o.QueryTable(new(Chirp)).CountWithCtx(ctx)
	if err != nil {
		c.writeError(http.StatusInternalServerError, "internal_error", "Internal server error")
		return
	}

	var chirps []Chirp
	if total > 0 && int64(offset) < total {
		_, err = o.QueryTable(new(Chirp)).
			RelatedSel("Author").
			OrderBy(orderCols...).
			Limit(size, offset).
			AllWithCtx(ctx, &chirps)
		if err != nil {
			c.writeError(http.StatusInternalServerError, "internal_error", "Internal server error")
			return
		}
	}

	results := make([]ChirpOutput, 0, len(chirps))
	for _, ch := range chirps {
		results = append(results, projectChirp(ch))
	}

	c.writeJSON(http.StatusOK, ListEnvelope{
		Results: results,
		Page: PageMeta{
			Limit:  size,
			Offset: offset,
		},
		Total: total,
	})
}

// Detail handles GET /api/v1/chirps/:id/ (and without trailing slash).
func (c *ChirpController) Detail() {
	rawID := c.Ctx.Input.Param(":id")
	id, err := strconv.ParseInt(rawID, 10, 64)
	if err != nil || id < 1 {
		c.writeError(http.StatusNotFound, "not_found", "Not found")
		return
	}

	ctx := c.Ctx.Request.Context()
	o := orm.NewOrm()

	var chirp Chirp
	err = o.QueryTable(new(Chirp)).
		Filter("id", id).
		RelatedSel("Author").
		OneWithCtx(ctx, &chirp)
	if errors.Is(err, orm.ErrNoRows) {
		c.writeError(http.StatusNotFound, "not_found", "Not found")
		return
	}
	if err != nil {
		c.writeError(http.StatusInternalServerError, "internal_error", "Internal server error")
		return
	}

	c.writeJSON(http.StatusOK, projectChirp(chirp))
}

func envString(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envInt(key string, fallback int) int {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		fmt.Fprintf(os.Stderr, "invalid %s=%q, using default %d\n", key, raw, fallback)
		return fallback
	}
	return n
}

func main() {
	dsn := envString("DATABASE_URL", defaultDatabaseURL)
	host := envString("HOST", defaultHost)
	port := envString("PORT", defaultPort)
	maxOpenConns := envInt("MAX_OPEN_CONNS", defaultMaxOpenConns)
	maxIdleConns := envInt("MAX_IDLE_CONNS", defaultMaxIdleConns)

	// Silence Beego access/info logs to match benchmark baseline.
	logs.SetLevel(logs.LevelError)
	orm.Debug = false

	if err := orm.RegisterDriver("postgres", orm.DRPostgres); err != nil {
		fmt.Fprintf(os.Stderr, "register postgres driver: %v\n", err)
		os.Exit(1)
	}
	orm.RegisterModel(new(Author), new(Chirp))

	if err := orm.RegisterDataBase(
		"default",
		"postgres",
		dsn,
		orm.MaxOpenConnections(maxOpenConns),
		orm.MaxIdleConnections(maxIdleConns),
	); err != nil {
		fmt.Fprintf(os.Stderr, "register database: %v\n", err)
		os.Exit(1)
	}

	// Configure Beego v2 for production JSON API serving.
	web.BConfig.AppName = "chirps-beego"
	web.BConfig.RunMode = web.PROD
	web.BConfig.CopyRequestBody = false
	web.BConfig.EnableErrorsShow = false
	web.BConfig.EnableErrorsRender = false
	web.BConfig.Listen.EnableAdmin = false
	web.BConfig.WebConfig.AutoRender = false
	web.BConfig.Log.AccessLogs = false
	web.BConfig.Log.EnableStaticLogs = false

	ns := web.NewNamespace("/api/v1",
		web.NSRouter("/chirps", &ChirpController{}, "get:List"),
		web.NSRouter("/chirps/:id", &ChirpController{}, "get:Detail"),
	)
	web.AddNamespace(ns)

	addr := host + ":" + port
	fmt.Fprintf(
		os.Stderr,
		"chirps-beego listening on %s (GOMAXPROCS=%d runmode=%s pool=%d/%d)\n",
		addr,
		runtime.GOMAXPROCS(0),
		web.BConfig.RunMode,
		maxOpenConns,
		maxIdleConns,
	)

	web.Run(addr)
}

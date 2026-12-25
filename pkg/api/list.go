package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"sort"
	"strconv"
	"strings"

	"github.com/cicadalabsmv/cicadel/internal/gormquery"
	"github.com/cicadalabsmv/cicadel/pkg/paginate"
	"github.com/cicadalabsmv/cicadel/pkg/response"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/schema"
)

// ListOptions declares the only query columns a client may address. Keys are
// public parameter names; values are model DB column names validated at use.
// CursorKey must be a dedicated secret of at least 32 bytes for cursor mode.
type ListOptions struct {
	Filters               map[string]string
	Search                []string
	Ordering              map[string]string
	PageSize, MaxPageSize int
	CursorKey             []byte
	// CountMode optionally selects how offset pagination computes total counts
	// (paginate.CountWindow, paginate.CountAutocommit, or paginate.CountTransaction).
	// When zero and TransactionalCount is false, Resource list endpoints default
	// to paginate.CountWindow (single-statement COUNT(*) OVER() with automatic
	// autocommit fallback for joins/grouping).
	CountMode paginate.CountMode
	// TransactionalCount forces a read-only REPEATABLE READ transaction around
	// COUNT(*) and SELECT when CountMode is zero.
	TransactionalCount bool
}

func (o ListOptions) validate(s *schema.Schema) error {
	if o.PageSize < 0 || o.MaxPageSize < 0 || o.PageSize > 10000 || o.MaxPageSize > 10000 || o.PageSize > 0 && o.MaxPageSize > 0 && o.PageSize > o.MaxPageSize {
		return fmt.Errorf("api: invalid page sizes")
	}
	if len(o.CursorKey) > 0 && len(o.CursorKey) < 32 {
		return fmt.Errorf("api: cursor key must contain at least 32 bytes")
	}
	reserved := map[string]bool{"page": true, "size": true, "cursor": true, "order": true, "q": true}
	check := func(col string) error {
		if s.FieldsByDBName[col] == nil {
			return fmt.Errorf("api: undeclared model column %q", col)
		}
		return nil
	}
	for name, col := range o.Filters {
		if name == "" || reserved[name] {
			return fmt.Errorf("api: invalid filter name %q", name)
		}
		if err := check(col); err != nil {
			return err
		}
	}
	for name, col := range o.Ordering {
		if name == "" || strings.HasPrefix(name, "-") {
			return fmt.Errorf("api: invalid ordering name %q", name)
		}
		if err := check(col); err != nil {
			return err
		}
	}
	for _, col := range o.Search {
		if err := check(col); err != nil {
			return err
		}
	}
	return nil
}

func (o ListOptions) parameterNames() []string {
	names := []string{"page", "size", "cursor", "q", "order"}
	for k := range o.Filters {
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}

func (o ListOptions) parameterSchemas() map[string]map[string]any {
	out := map[string]map[string]any{
		"page":   {"type": "integer", "minimum": 1},
		"size":   {"type": "integer", "minimum": 1},
		"cursor": {"type": "string"},
		"q":      {"type": "string"},
		"order":  {"type": "string"},
	}
	maximum := o.MaxPageSize
	if maximum == 0 {
		maximum = 100
	}
	out["size"]["maximum"] = maximum
	if len(o.CursorKey) == 0 {
		delete(out, "cursor")
	}
	if len(o.Search) == 0 {
		delete(out, "q")
	}
	if len(o.Ordering) == 0 {
		delete(out, "order")
	} else {
		values := make([]string, 0, 2*len(o.Ordering))
		for name := range o.Ordering {
			values = append(values, name, "-"+name)
		}
		sort.Strings(values)
		out["order"]["enum"] = values
	}
	for name := range o.Filters {
		out[name] = map[string]any{"type": "string"}
	}
	return out
}

type listEnvelope[T any] struct {
	Results    []T    `json:"results"`
	Page       Page   `json:"page"`
	Total      int64  `json:"total"`
	NextCursor string `json:"next_cursor,omitempty"`
}
type cursorPayload struct {
	ID    string `json:"id"`
	Query string `json:"query"`
}

func signCursor(key []byte, p cursorPayload) (string, error) {
	raw, e := json.Marshal(p)
	if e != nil {
		return "", e
	}
	mac := hmac.New(sha256.New, key)
	mac.Write(raw)
	return base64.RawURLEncoding.EncodeToString(raw) + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}
func verifyCursor(key []byte, token string) (cursorPayload, error) {
	var p cursorPayload
	parts := strings.Split(token, ".")
	if len(parts) != 2 || len(token) > 2048 {
		return p, fmt.Errorf("invalid cursor")
	}
	raw, e := base64.RawURLEncoding.DecodeString(parts[0])
	if e != nil {
		return p, e
	}
	sig, e := base64.RawURLEncoding.DecodeString(parts[1])
	if e != nil {
		return p, e
	}
	mac := hmac.New(sha256.New, key)
	mac.Write(raw)
	if !hmac.Equal(sig, mac.Sum(nil)) {
		return p, fmt.Errorf("invalid cursor signature")
	}
	e = json.Unmarshal(raw, &p)
	return p, e
}

type compiledFilter struct {
	param string
	dbCol string
}

type compiledResource[M, I, O any] struct {
	c              Resource[M, I, O]
	writeOptions   WriteOptions
	pk             *schema.Field
	pkKind         reflect.Kind
	pageSize       int
	maxPageSize    int
	allowedParams  map[string]struct{}
	filters        []compiledFilter
	ordering       map[string]string
	searchCols     []string
	emptyQueryHash string
	defaultOrder   clause.OrderBy
	countMode      paginate.CountMode
}

func compileResource[M, I, O any](c Resource[M, I, O], modelSchema *schema.Schema, pk *schema.Field) *compiledResource[M, I, O] {
	pageSize := c.List.PageSize
	if pageSize == 0 {
		pageSize = 20
	}
	maxPageSize := c.List.MaxPageSize
	if maxPageSize == 0 {
		maxPageSize = 100
	}
	allowed := make(map[string]struct{}, 5+len(c.List.Filters))
	for _, name := range []string{"page", "size", "cursor", "q", "order"} {
		allowed[name] = struct{}{}
	}
	filters := make([]compiledFilter, 0, len(c.List.Filters))
	for param, col := range c.List.Filters {
		allowed[param] = struct{}{}
		dbCol := modelSchema.FieldsByDBName[col].DBName
		filters = append(filters, compiledFilter{param: param, dbCol: dbCol})
	}
	ordering := make(map[string]string, len(c.List.Ordering))
	for name, col := range c.List.Ordering {
		ordering[name] = modelSchema.FieldsByDBName[col].DBName
	}
	searchCols := make([]string, 0, len(c.List.Search))
	for _, col := range c.List.Search {
		searchCols = append(searchCols, modelSchema.FieldsByDBName[col].DBName)
	}
	countMode := c.List.CountMode
	if countMode == 0 {
		if c.List.TransactionalCount {
			countMode = paginate.CountTransaction
		} else {
			countMode = paginate.CountWindow
		}
	}
	return &compiledResource[M, I, O]{
		c:              c,
		pk:             pk,
		pkKind:         pk.FieldType.Kind(),
		pageSize:       pageSize,
		maxPageSize:    maxPageSize,
		allowedParams:  allowed,
		filters:        filters,
		ordering:       ordering,
		searchCols:     searchCols,
		emptyQueryHash: response.ETag(nil),
		defaultOrder: clause.OrderBy{
			Columns: []clause.OrderByColumn{{Column: clause.Column{Table: clause.CurrentTable, Name: pk.DBName}, Desc: false}},
		},
		countMode: countMode,
	}
}

func formatPKValue(v any) string {
	switch id := v.(type) {
	case int64:
		return strconv.FormatInt(id, 10)
	case int:
		return strconv.Itoa(id)
	case int32:
		return strconv.FormatInt(int64(id), 10)
	case uint64:
		return strconv.FormatUint(id, 10)
	case uint:
		return strconv.FormatUint(uint64(id), 10)
	case uint32:
		return strconv.FormatUint(uint64(id), 10)
	case string:
		return id
	default:
		return fmt.Sprint(v)
	}
}

func listResource[M, I, O any](w http.ResponseWriter, r *http.Request, cr *compiledResource[M, I, O]) error {
	c := cr.c
	var values url.Values
	if r.URL.RawQuery != "" {
		values = r.URL.Query()
		for name, v := range values {
			if _, ok := cr.allowedParams[name]; !ok || len(v) != 1 {
				return &RequestError{Status: 400, Code: "invalid_parameters", Message: "Invalid list parameters", Fields: map[string]string{name: "Unknown or repeated parameter"}}
			}
		}
		if values.Has("cursor") && (values.Has("page") || values.Has("order")) {
			return &RequestError{Status: 400, Code: "invalid_parameters", Message: "Cursor cannot be combined with page or order"}
		}
		if values.Has("cursor") && len(c.List.CursorKey) < 32 {
			return fmt.Errorf("api: cursor key must contain at least 32 bytes")
		}
	}
	var zeroModel M
	q := c.Scope(r, gormquery.New(r.Context(), c.DB).Model(&zeroModel))
	if q == nil {
		return fmt.Errorf("api: nil scope")
	}
	if c.ObjectScope != nil {
		q = c.ObjectScope(r, q)
		if q == nil {
			return fmt.Errorf("api: nil object scope")
		}
	}
	if len(values) > 0 {
		for _, f := range cr.filters {
			if v, ok := values[f.param]; ok {
				q = q.Where(clause.Eq{Column: clause.Column{Table: clause.CurrentTable, Name: f.dbCol}, Value: v[0]})
			}
		}
		if search := values.Get("q"); search != "" {
			if len(cr.searchCols) == 0 || len(search) > 256 {
				return &RequestError{Status: 400, Code: "invalid_parameters", Message: "Search is unavailable or too long"}
			}
			escaped := "%" + strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(search, "\\", "\\\\"), "%", "\\%"), "_", "\\_") + "%"
			terms := make([]clause.Expression, 0, len(cr.searchCols))
			for _, dbCol := range cr.searchCols {
				// SQLite needs an explicit escape character to match
				// the same literal wildcards as PostgreSQL.
				column := clause.Column{Table: clause.CurrentTable, Name: dbCol}
				terms = append(terms, clause.Expr{SQL: `? LIKE ? ESCAPE '\'`, Vars: []any{column, escaped}})
			}
			q = q.Where(clause.Or(terms...))
		}
	}
	size := cr.pageSize
	if len(values) > 0 && values.Has("size") {
		rawSize := values.Get("size")
		n, e := strconv.Atoi(rawSize)
		if e != nil || n < 1 || n > cr.maxPageSize || strconv.Itoa(n) != rawSize {
			return &RequestError{Status: 400, Code: "invalid_parameters", Message: "Invalid size"}
		}
		size = n
	}
	if len(values) > 0 && values.Has("cursor") {
		return cursorList(w, r, cr, q, values, size)
	}
	order := ""
	if len(values) > 0 {
		order = values.Get("order")
	}
	if order == "" {
		q = q.Clauses(cr.defaultOrder)
	} else {
		desc := strings.HasPrefix(order, "-")
		name := strings.TrimPrefix(order, "-")
		dbCol, ok := cr.ordering[name]
		if !ok {
			return &RequestError{Status: 400, Code: "invalid_parameters", Message: "Unknown ordering"}
		}
		columns := []clause.OrderByColumn{{Column: clause.Column{Table: clause.CurrentTable, Name: dbCol}, Desc: desc}}
		if dbCol != cr.pk.DBName {
			columns = append(columns, clause.OrderByColumn{Column: clause.Column{Table: clause.CurrentTable, Name: cr.pk.DBName}, Desc: desc})
		}
		q = q.Clauses(clause.OrderBy{Columns: columns})
	}
	var req paginate.Request
	if len(values) == 0 {
		req = paginate.Request{Number: 1, Size: cr.pageSize}
	} else {
		var e error
		req, e = paginate.ParseValues(values, paginate.Options{PerPage: cr.pageSize, MaxPerPage: cr.maxPageSize, SizeParam: "size"})
		if e != nil {
			return &RequestError{Status: 400, Code: "invalid_parameters", Message: "Invalid page"}
		}
	}
	page, e := paginate.QueryWithOptions[M](r.Context(), q, req, paginate.QueryOptions{CountMode: cr.countMode})
	if e != nil {
		return dbRequestError(e)
	}
	out := make([]O, 0, len(page.Items))
	for _, m := range page.Items {
		out = append(out, c.Projection.Map(m))
	}
	return writeRepresentation(w, r, 200, listEnvelope[O]{Results: out, Page: Page{Limit: page.Size, Offset: (page.Number - 1) * page.Size}, Total: page.Total}, cr.writeOptions, true)
}

func cursorList[M, I, O any](w http.ResponseWriter, r *http.Request, cr *compiledResource[M, I, O], q *gorm.DB, values url.Values, size int) error {
	c := cr.c
	key := c.List.CursorKey
	if len(key) < 32 {
		return fmt.Errorf("api: cursor key required")
	}
	token := values.Get("cursor")
	hash := cr.emptyQueryHash
	extra := 0
	for k := range values {
		if k != "cursor" && k != "size" {
			extra++
		}
	}
	if extra > 0 {
		filtered := make(url.Values, extra)
		for k, v := range values {
			if k != "cursor" && k != "size" {
				filtered[k] = v
			}
		}
		hash = response.ETag([]byte(filtered.Encode()))
	}
	if token != "" {
		p, e := verifyCursor(key, token)
		if e != nil || p.Query != hash || p.ID == "" {
			return &RequestError{Status: 400, Code: "invalid_cursor", Message: "Invalid cursor"}
		}
		q = q.Where(clause.Gt{Column: clause.Column{Table: clause.CurrentTable, Name: cr.pk.DBName}, Value: p.ID})
	}
	rows := make([]M, 0, size+1)
	e := q.Order(clause.OrderByColumn{Column: clause.Column{Table: clause.CurrentTable, Name: cr.pk.DBName}}).Limit(size + 1).Find(&rows).Error
	if e != nil {
		return dbRequestError(e)
	}
	more := len(rows) > size
	if more {
		rows = rows[:size]
	}
	out := make([]O, 0, len(rows))
	for _, m := range rows {
		out = append(out, c.Projection.Map(m))
	}
	next := ""
	if more && len(rows) > 0 {
		v, _ := cr.pk.ValueOf(r.Context(), reflect.ValueOf(&rows[len(rows)-1]))
		next, e = signCursor(key, cursorPayload{ID: formatPKValue(v), Query: hash})
		if e != nil {
			return e
		}
	}
	return writeRepresentation(w, r, 200, listEnvelope[O]{Results: out, Page: Page{Limit: size}, NextCursor: next}, cr.writeOptions, true)
}

// Package paginate splits ordered results into numbered pages and renders
// accessible page navigation. Page numbers start at 1.
package paginate

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/internal/gormquery"
	"gorm.io/gorm"
)

// MaxPageNumber bounds requested page numbers so offsets cannot overflow.
const MaxPageNumber = 1_000_000

var (
	// ErrInvalidPage reports a malformed or out-of-bounds request parameter.
	// Handlers usually answer 400.
	ErrInvalidPage = errors.New("invalid page")
	// ErrPageNotFound reports a page number past the last page. Handlers usually
	// answer 404. Page 1 of an empty result is never an error.
	ErrPageNotFound = errors.New("page not found")
	// ErrUnordered reports a query without ORDER BY; unordered pages can repeat
	// or skip rows between requests.
	ErrUnordered = errors.New("paginated queries require an Order clause")
)

// Options configures request parsing. Zero values use the defaults.
type Options struct {
	// PerPage is the page size when the request does not choose one. Default 20.
	PerPage int
	// MaxPerPage bounds a client-chosen page size. Default 100.
	MaxPerPage int
	// Param names the page-number query parameter. Default "page".
	Param string
	// SizeParam names an optional client page-size parameter. Empty disables it.
	SizeParam string
}

func (o Options) normalized() (Options, error) {
	if o.PerPage == 0 {
		o.PerPage = 20
	}
	if o.MaxPerPage == 0 {
		o.MaxPerPage = 100
	}
	if o.Param == "" {
		o.Param = "page"
	}
	if o.PerPage < 1 || o.MaxPerPage < o.PerPage || o.MaxPerPage > 10_000 || o.Param == o.SizeParam {
		return o, fmt.Errorf("paginate: invalid options")
	}
	return o, nil
}

// Request is a validated page selection.
type Request struct {
	Number, Size int
	param        string
	sizeParam    string
	query        url.Values
}

// Parse reads the page number (and optional page size) from the query string.
// A missing page means page 1. Malformed, zero, negative or too-large values
// return ErrInvalidPage.
func Parse(r *http.Request, options Options) (Request, error) {
	return ParseValues(r.URL.Query(), options)
}

// ParseValues reads the page number (and optional page size) from already-parsed
// query values, avoiding redundant r.URL.Query() calls when the caller has
// already parsed the query string.
func ParseValues(query url.Values, options Options) (Request, error) {
	o, err := options.normalized()
	if err != nil {
		return Request{}, err
	}
	req := Request{Number: 1, Size: o.PerPage, param: o.Param, sizeParam: o.SizeParam, query: query}
	parse := func(name string, max int, dst *int) error {
		values, ok := query[name]
		if !ok {
			return nil
		}
		if len(values) != 1 {
			return fmt.Errorf("%w: %s must appear once", ErrInvalidPage, name)
		}
		n, err := strconv.Atoi(values[0])
		if err != nil || n < 1 || n > max {
			return fmt.Errorf("%w: %s must be an integer from 1 to %d", ErrInvalidPage, name, max)
		}
		*dst = n
		return nil
	}
	if err := parse(o.Param, MaxPageNumber, &req.Number); err != nil {
		return Request{}, err
	}
	if o.SizeParam != "" {
		if err := parse(o.SizeParam, o.MaxPerPage, &req.Size); err != nil {
			return Request{}, err
		}
	}
	return req, nil
}

// Page is one page of results plus the information needed to link to others.
type Page[T any] struct {
	Items   []T
	Number  int
	Size    int
	Total   int64
	Pages   int
	request Request
}

// HasPrevious and HasNext report adjacent pages.
func (p Page[T]) HasPrevious() bool { return p.Number > 1 }
func (p Page[T]) HasNext() bool     { return p.Number < p.Pages }

// Start and End are the 1-based positions of the first and last item on the
// page, or 0 for an empty result.
func (p Page[T]) Start() int64 {
	if p.Total == 0 {
		return 0
	}
	return int64(p.Number-1)*int64(p.Size) + 1
}
func (p Page[T]) End() int64 {
	if p.Total == 0 {
		return 0
	}
	return p.Start() + int64(len(p.Items)) - 1
}

// URL returns a query-only relative link ("?page=2&q=go") to page number. It
// resolves against the current page, preserving every other query parameter;
// page 1 omits the page parameter. Links never contain a scheme, host or path.
func (p Page[T]) URL(number int) string {
	param := p.request.param
	if len(p.request.query) == 0 {
		if number <= 1 {
			return "?"
		}
		return "?" + url.QueryEscape(param) + "=" + strconv.Itoa(number)
	}
	query := make(url.Values, len(p.request.query)+1)
	for k, v := range p.request.query {
		if k == param {
			continue
		}
		query[k] = v
	}
	if number > 1 {
		query[param] = []string{strconv.Itoa(number)}
	}
	return "?" + query.Encode()
}

// Link is one entry of an elided page range. Gap entries have no number.
type Link struct {
	Number  int
	URL     string
	Current bool
	Gap     bool
}

// Links lists pages around the current one, eliding long ranges: onEachSide
// pages either side of the current page and onEnds pages at each end are
// shown, matching Django's Paginator.get_elided_page_range. Negative arguments
// are treated as zero.
func (p Page[T]) Links(onEachSide, onEnds int) []Link {
	onEachSide, onEnds = max(onEachSide, 0), max(onEnds, 0)
	param := p.request.param
	var sharedQuery url.Values
	var pageVal [1]string
	var escapedParam string
	if len(p.request.query) == 0 {
		escapedParam = url.QueryEscape(param)
	} else {
		sharedQuery = make(url.Values, len(p.request.query)+1)
		for k, v := range p.request.query {
			if k != param {
				sharedQuery[k] = v
			}
		}
	}
	formatURL := func(n int) string {
		if sharedQuery == nil {
			if n <= 1 {
				return "?"
			}
			return "?" + escapedParam + "=" + strconv.Itoa(n)
		}
		if n <= 1 {
			delete(sharedQuery, param)
		} else {
			pageVal[0] = strconv.Itoa(n)
			sharedQuery[param] = pageVal[:]
		}
		return "?" + sharedQuery.Encode()
	}

	var links []Link
	add := func(from, to int) {
		for n := from; n <= to; n++ {
			links = append(links, Link{Number: n, URL: formatURL(n), Current: n == p.Number})
		}
	}
	if p.Pages <= (onEachSide+onEnds)*2 {
		add(1, p.Pages)
		return links
	}
	if p.Number > 1+onEachSide+onEnds+1 {
		add(1, onEnds)
		links = append(links, Link{Gap: true})
		add(p.Number-onEachSide, p.Number)
	} else {
		add(1, p.Number)
	}
	if p.Number < p.Pages-onEachSide-onEnds-1 {
		add(p.Number+1, p.Number+onEachSide)
		links = append(links, Link{Gap: true})
		add(p.Pages-onEnds+1, p.Pages)
	} else {
		add(p.Number+1, p.Pages)
	}
	return links
}

func pageCount(total int64, size int) int {
	if total == 0 {
		return 1
	}
	return int((total + int64(size) - 1) / int64(size))
}

func (r Request) validate() error {
	if r.Number < 1 || r.Number > MaxPageNumber || r.Size < 1 || r.Size > 10_000 {
		return fmt.Errorf("%w: page %d size %d", ErrInvalidPage, r.Number, r.Size)
	}
	return nil
}

// Slice paginates an in-memory slice. The returned items share its backing array.
func Slice[T any](items []T, req Request) (Page[T], error) {
	if err := req.validate(); err != nil {
		return Page[T]{}, err
	}
	total := int64(len(items))
	page := Page[T]{Number: req.Number, Size: req.Size, Total: total, Pages: pageCount(total, req.Size), request: req}
	if req.Number > page.Pages {
		return Page[T]{}, ErrPageNotFound
	}
	start := (req.Number - 1) * req.Size
	end := min(start+req.Size, len(items))
	page.Items = items[start:end:end]
	return page, nil
}

// CountMode selects how QueryWithOptions obtains total row counts.
type CountMode int

const (
	// CountTransaction runs COUNT(*) and SELECT inside one read-only
	// REPEATABLE READ transaction (4 SQL round trips; Query's default).
	CountTransaction CountMode = iota
	// CountWindow uses PostgreSQL COUNT(*) OVER() in a single autocommit
	// SELECT statement (1 SQL round trip, single MVCC snapshot). Queries with
	// Joins, Preloads, GROUP BY, DISTINCT, or custom Select clauses fall back
	// automatically to CountAutocommit.
	CountWindow
	// CountAutocommit runs COUNT(*) and SELECT as two standalone autocommit
	// queries without a REPEATABLE READ transaction wrapper (2 SQL round trips).
	CountAutocommit
)

// QueryOptions configures pagination execution in QueryWithOptions.
type QueryOptions struct {
	CountMode CountMode
}

// Query counts and loads one page of query, which must include an Order clause.
// Count and fetch run in one read-only REPEATABLE READ transaction, so the
// totals and items come from the same snapshot. Pass a query scoped to rows the
// current user may see; pagination applies no authorization of its own.
func Query[T any](ctx context.Context, query *gorm.DB, req Request) (Page[T], error) {
	return QueryWithOptions[T](ctx, query, req, QueryOptions{CountMode: CountTransaction})
}

// QueryWithOptions counts and loads one page of query using opts.CountMode.
func QueryWithOptions[T any](ctx context.Context, query *gorm.DB, req Request, opts QueryOptions) (Page[T], error) {
	if err := req.validate(); err != nil {
		return Page[T]{}, err
	}
	if query == nil {
		return Page[T]{}, errors.New("paginate: query is required")
	}
	if _, ordered := query.Statement.Clauses["ORDER BY"]; !ordered {
		return Page[T]{}, ErrUnordered
	}
	page := Page[T]{Number: req.Number, Size: req.Size, request: req}
	offset := (req.Number - 1) * req.Size

	if opts.CountMode == CountWindow && !inTransaction(query) && canUseWindowCount(query) {
		p, ok, err := queryWindow[T](gormquery.New(ctx, query), req, offset)
		if ok {
			return p, err
		}
	}

	run := func(tx *gorm.DB) error {
		countTx := gormquery.New(ctx, tx)
		if countTx.Statement.Model == nil {
			countTx = countTx.Model(new(T))
		}
		if err := countTx.Count(&page.Total).Error; err != nil {
			return err
		}
		page.Pages = pageCount(page.Total, req.Size)
		if req.Number > page.Pages {
			return ErrPageNotFound
		}
		if page.Total == 0 {
			page.Items = []T{}
			return nil
		}
		remaining := page.Total - int64(offset)
		capHint := req.Size
		if remaining > 0 && remaining < int64(capHint) {
			capHint = int(remaining)
		}
		page.Items = make([]T, 0, capHint)
		return gormquery.New(ctx, tx).Offset(offset).Limit(req.Size).Find(&page.Items).Error
	}

	var err error
	if inTransaction(query) || opts.CountMode == CountAutocommit || opts.CountMode == CountWindow {
		err = run(query)
	} else {
		if query.Statement.Context != ctx {
			query = gormquery.New(ctx, query)
		}
		err = query.Transaction(run, readOnlySnapshot)
	}
	if err != nil {
		return Page[T]{}, err
	}
	if page.Items == nil {
		page.Items = []T{}
	}
	return page, nil
}

func canUseWindowCount(q *gorm.DB) bool {
	st := q.Statement
	if st == nil {
		return false
	}
	if st.Distinct || len(st.Joins) > 0 || len(st.Preloads) > 0 || len(st.Selects) > 0 {
		return false
	}
	if _, hasGroup := st.Clauses["GROUP BY"]; hasGroup {
		return false
	}
	if _, hasHaving := st.Clauses["HAVING"]; hasHaving {
		return false
	}
	if _, hasSelect := st.Clauses["SELECT"]; hasSelect {
		return false
	}
	return true
}

type windowRow[T any] struct {
	Item  T     `gorm:"embedded"`
	Total int64 `gorm:"column:_cicadel_total"`
}

func queryWindow[T any](tx *gorm.DB, req Request, offset int) (Page[T], bool, error) {
	table := tx.Statement.Table
	if table == "" {
		if tx.Statement.Schema != nil {
			table = tx.Statement.Schema.Table
		} else {
			if err := tx.Statement.Parse(new(T)); err != nil {
				return Page[T]{}, false, nil
			}
			table = tx.Statement.Schema.Table
		}
	}
	if table == "" || strings.ContainsAny(table, " \t\r\n;\"'") {
		return Page[T]{}, false, nil
	}
	qTable, err := database.QuoteIdent(table)
	if err != nil {
		return Page[T]{}, false, nil
	}
	rows := make([]windowRow[T], 0, req.Size)
	err = tx.Table(table).
		Select(qTable + ".*, COUNT(*) OVER() AS _cicadel_total").
		Offset(offset).
		Limit(req.Size).
		Find(&rows).Error
	if err != nil {
		return Page[T]{}, true, err
	}
	page := Page[T]{Number: req.Number, Size: req.Size, request: req}
	if len(rows) == 0 {
		if req.Number > 1 {
			return Page[T]{}, true, ErrPageNotFound
		}
		page.Total = 0
		page.Pages = 1
		page.Items = []T{}
		return page, true, nil
	}
	page.Total = rows[0].Total
	page.Pages = pageCount(page.Total, req.Size)
	page.Items = make([]T, len(rows))
	for i := range rows {
		page.Items[i] = rows[i].Item
	}
	return page, true, nil
}

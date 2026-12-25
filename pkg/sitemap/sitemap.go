// Package sitemap generates XML sitemaps and sitemap indexes conforming to
// the sitemaps.org 0.9 protocol.
//
// # Large sections
//
// Use [Section.Count] and [Section.Page] for database-backed sections. The
// index otherwise loads every item just to count it. Keep the count and pages
// on the same snapshot, ordered by a unique indexed key. For deep pages,
// precompute the last key before each page boundary. Page can look up that
// key by offset and limit and query WHERE id > $1 ORDER BY id LIMIT $2.
// Use the first rows for offset zero. Refresh the boundaries and count
// together when the snapshot or [Config.MaxURLs] changes.
//
// # Caching
//
// GET and HEAD return an ETag derived from the validated XML. A matching
// If-None-Match saves bandwidth with a 304 response. The origin still runs
// callbacks and builds the document to compute the tag and content length.
//
// To skip generation on repeated public requests, use a reverse proxy or
// wrap the [Site] with cache/httpcache.Middleware. Choose a positive TTL
// within the freshness budget, size MaxBodyBytes for the largest page (the
// default is 1 MiB), and enable Coalesce to share concurrent misses. Include
// Content-Length and X-Content-Type-Options in CopyHeaders. Cache hits replay
// the stored status, so bypass the cache for conditional requests via
// httpcache.Config.Key and delegate other keys to httpcache.CacheKey to
// retain the page query.
package sitemap

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/response"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"golang.org/x/mod/semver"
)

const (
	modulePath = "github.com/cicadalabsmv/cicadel"

	// Namespace is the sitemaps.org 0.9 XML namespace.
	Namespace = "http://www.sitemaps.org/schemas/sitemap/0.9"

	// DefaultMaxURLs is the maximum number of URLs per sitemap file allowed by
	// the sitemaps.org 0.9 specification.
	DefaultMaxURLs = 50000

	// MaxURLsLimit is the protocol upper bound for Config.MaxURLs.
	MaxURLsLimit = 50000

	// DefaultCacheControl is sent on successful sitemap responses when
	// Config.CacheControl is empty.
	DefaultCacheControl = "public, max-age=3600"
)

// ChangeFreq describes how frequently a URL is likely to change.
type ChangeFreq string

const (
	Always  ChangeFreq = "always"
	Hourly  ChangeFreq = "hourly"
	Daily   ChangeFreq = "daily"
	Weekly  ChangeFreq = "weekly"
	Monthly ChangeFreq = "monthly"
	Yearly  ChangeFreq = "yearly"
	Never   ChangeFreq = "never"
)

// Valid reports whether c is one of the seven sitemaps.org 0.9 change
// frequency values.
func (c ChangeFreq) Valid() bool {
	switch c {
	case Always, Hourly, Daily, Weekly, Monthly, Yearly, Never:
		return true
	default:
		return false
	}
}

// Item describes one URL entry in a sitemap.
type Item struct {
	// Path is a local absolute path validated with response.LocalPath, joined
	// against Config.BaseURL to form <loc>.
	Path string
	// LastMod is emitted as RFC 3339 UTC when non-zero.
	LastMod time.Time
	// ChangeFreq is emitted when non-empty and must satisfy Valid.
	ChangeFreq ChangeFreq
	// Priority is omitted when 0; otherwise it must be in (0, 1.0].
	Priority float64
}

// Validate checks that i satisfies all sitemap protocol and safety rules.
func (i Item) Validate() error {
	if !utf8.ValidString(i.Path) || !response.LocalPath(i.Path) {
		return fmt.Errorf("sitemap: invalid item path %q", i.Path)
	}
	if i.ChangeFreq != "" && !i.ChangeFreq.Valid() {
		return fmt.Errorf("sitemap: invalid changefreq %q", i.ChangeFreq)
	}
	if math.IsNaN(i.Priority) || math.IsInf(i.Priority, 0) || i.Priority < 0 || i.Priority > 1 {
		return fmt.Errorf("sitemap: priority %v must be between 0 and 1.0", i.Priority)
	}
	return nil
}

// Section supplies one named group of sitemap URLs. Provide either Items (for
// small sets loaded at once) or both Count and Page (for paginated datasets).
// Callbacks must be safe for concurrent use. A multi-section index can call
// Items or Count for up to four sections concurrently per request.
type Section struct {
	Name  string
	Items func(ctx context.Context) ([]Item, error)
	Count func(ctx context.Context) (int, error)
	Page  func(ctx context.Context, offset, limit int) ([]Item, error)
}

// Config configures a sitemap Site.
type Config struct {
	// BaseURL is the public origin (http or https scheme and host, with no
	// path, query, fragment, or credentials), e.g. "https://example.com".
	BaseURL string
	// Sections lists one or more uniquely named sitemap sections.
	Sections []Section
	// MaxURLs bounds the number of URLs per <urlset> page (1..50000). Default
	// is DefaultMaxURLs (50000).
	MaxURLs int
	// CacheControl sets the Cache-Control header on 200 and 304 responses. Default
	// is DefaultCacheControl ("public, max-age=3600").
	CacheControl string
}

var sectionNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)

// Site serves /sitemap.xml and per-section sitemap pages.
type Site struct {
	xmlBaseURL   string
	sections     []Section
	byName       map[string]Section
	maxURLs      int
	cacheControl string
	router       *urls.Router
}

// New validates cfg and constructs a Site.
func New(cfg Config) (*Site, error) {
	baseURL, err := validateBaseURL(cfg.BaseURL)
	if err != nil {
		return nil, err
	}
	if len(cfg.Sections) == 0 {
		return nil, errors.New("sitemap: at least one section is required")
	}
	maxURLs := cfg.MaxURLs
	if maxURLs == 0 {
		maxURLs = DefaultMaxURLs
	}
	if maxURLs < 1 || maxURLs > MaxURLsLimit {
		return nil, fmt.Errorf("sitemap: MaxURLs must be between 1 and %d", MaxURLsLimit)
	}
	cacheControl := cfg.CacheControl
	if cacheControl == "" {
		cacheControl = DefaultCacheControl
	}
	if !utf8.ValidString(cacheControl) || strings.ContainsAny(cacheControl, "\r\n") {
		return nil, errors.New("sitemap: invalid CacheControl header value")
	}

	sections := make([]Section, len(cfg.Sections))
	byName := make(map[string]Section, len(cfg.Sections))
	for i, sec := range cfg.Sections {
		if !sectionNamePattern.MatchString(sec.Name) {
			return nil, fmt.Errorf("sitemap: invalid section name %q", sec.Name)
		}
		if _, dup := byName[sec.Name]; dup {
			return nil, fmt.Errorf("sitemap: duplicate section %q", sec.Name)
		}
		hasItems := sec.Items != nil
		hasCount := sec.Count != nil
		hasPage := sec.Page != nil
		if hasItems {
			if hasCount || hasPage {
				return nil, fmt.Errorf("sitemap: section %q cannot set both Items and Count/Page", sec.Name)
			}
		} else {
			if !hasCount || !hasPage {
				return nil, fmt.Errorf("sitemap: section %q requires either Items or both Count and Page", sec.Name)
			}
		}
		sections[i] = sec
		byName[sec.Name] = sec
	}

	var origin bytes.Buffer
	// Escape once for reuse in every <loc>. A bytes.Buffer never returns a write error.
	_ = xml.EscapeText(&origin, []byte(baseURL))
	s := &Site{
		xmlBaseURL:   origin.String(),
		sections:     sections,
		byName:       byName,
		maxURLs:      maxURLs,
		cacheControl: cacheControl,
	}
	router, err := urls.New(s.Routes()...)
	if err != nil {
		return nil, err
	}
	s.router = router
	return s, nil
}

func validateBaseURL(raw string) (string, error) {
	if raw == "" || !utf8.ValidString(raw) {
		return "", errors.New("sitemap: BaseURL is required")
	}
	for _, r := range raw {
		if r <= ' ' || r == 0x7f || r == '\\' {
			return "", fmt.Errorf("sitemap: invalid BaseURL %q", raw)
		}
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("sitemap: invalid BaseURL %q: %w", raw, err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("sitemap: BaseURL scheme must be http or https, got %q", u.Scheme)
	}
	if u.Opaque != "" || u.User != nil || u.Host == "" || u.Hostname() == "" {
		return "", fmt.Errorf("sitemap: BaseURL %q must specify only scheme and host", raw)
	}
	if u.Path != "" || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" {
		return "", fmt.Errorf("sitemap: BaseURL %q must not include path, query, or fragment", raw)
	}
	return scheme + "://" + u.Host, nil
}

// Routes returns the routes for the sitemap index and every configured section.
//
// GET /sitemap.xml serves a <urlset> directly when there is one section with at
// most one page, and a <sitemapindex> otherwise. Each section is served on an
// explicit root-level route /sitemap-<section>.xml (with 1-based ?page=N for
// paginated sections) so every sitemap stays at the site root per sitemaps.org
// 0.9 location rules and never conflicts with application wildcard routes.
func (s *Site) Routes() []urls.Route {
	routes := make([]urls.Route, 0, 1+len(s.sections))
	routes = append(routes, urls.Path(http.MethodGet, "/sitemap.xml", "sitemap:index", s.handleIndex))
	for _, sec := range s.sections {
		section := sec
		routes = append(routes, urls.Path(
			http.MethodGet,
			"/sitemap-"+section.Name+".xml",
			"sitemap:section:"+section.Name,
			func(w http.ResponseWriter, r *http.Request) {
				s.serveSection(w, r, section)
			},
		))
	}
	return routes
}

// App returns the installable Cicadel app descriptor for s.
func (s *Site) App() cicadel.App {
	return cicadel.App{
		Name: "sitemap",
		Manifest: &cicadel.Manifest{
			Module:  modulePath,
			Version: moduleVersion(),
			API:     cicadel.AppAPIVersion,
		},
		Routes: s.Routes(),
	}
}

// ServeHTTP dispatches sitemap requests through the site's router.
func (s *Site) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.router.ServeHTTP(w, r)
}

func (s *Site) handleIndex(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if err := ctx.Err(); err != nil {
		s.writeError(w, err)
		return
	}

	if len(s.sections) == 1 {
		sec := s.sections[0]
		if sec.Items != nil {
			items, err := sec.Items(ctx)
			if err != nil {
				s.writeError(w, err)
				return
			}
			if err := ctx.Err(); err != nil {
				s.writeError(w, err)
				return
			}
			if len(items) <= s.maxURLs {
				s.writeURLSet(w, r, items)
				return
			}
			pages := pageCount(len(items), s.maxURLs)
			s.writeIndex(w, r, []int{pages})
			return
		}

		total, err := sec.Count(ctx)
		if err != nil {
			s.writeError(w, err)
			return
		}
		if err := ctx.Err(); err != nil {
			s.writeError(w, err)
			return
		}
		if total < 0 {
			response.Error(w, http.StatusInternalServerError)
			return
		}
		if total == 0 {
			s.writeURLSet(w, r, nil)
			return
		}
		if total <= s.maxURLs {
			items, err := sec.Page(ctx, 0, s.maxURLs)
			if err != nil {
				s.writeError(w, err)
				return
			}
			if err := ctx.Err(); err != nil {
				s.writeError(w, err)
				return
			}
			if len(items) > s.maxURLs {
				response.Error(w, http.StatusInternalServerError)
				return
			}
			s.writeURLSet(w, r, items)
			return
		}
		pages := pageCount(total, s.maxURLs)
		s.writeIndex(w, r, []int{pages})
		return
	}

	pages, err := s.indexPages(ctx)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeIndex(w, r, pages)
}

// Keep a bounded window of counts in flight. Consume results in configuration
// order so a later, faster callback cannot change which error reaches the client.
func (s *Site) indexPages(ctx context.Context) ([]int, error) {
	const concurrency = 4
	type result struct {
		total      int
		err        error
		panicValue any
	}
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()

	start := func(i int, ch chan result) {
		wg.Go(func() {
			var res result
			defer func() {
				// Keep application panics on the request's recovery path.
				res.panicValue = recover()
				ch <- res
			}()
			if res.err = ctx.Err(); res.err == nil {
				res.total, res.err = sectionTotal(ctx, s.sections[i])
			}
		})
	}

	var pending [concurrency]chan result
	for i := range min(concurrency, len(s.sections)) {
		// A worker must be able to finish even if an earlier section fails.
		pending[i] = make(chan result, 1)
		start(i, pending[i])
	}
	pages := make([]int, len(s.sections))
	for i := range s.sections {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		ch := pending[i%concurrency]
		res := <-ch
		if res.panicValue != nil {
			panic(res.panicValue)
		}
		if res.err != nil {
			return nil, res.err
		}
		if res.total < 0 {
			return nil, errors.New("sitemap: negative section count")
		}
		pages[i] = pageCount(res.total, s.maxURLs)
		if next := i + concurrency; next < len(s.sections) {
			start(next, ch)
		}
	}
	return pages, ctx.Err()
}

func (s *Site) serveSection(w http.ResponseWriter, r *http.Request, sec Section) {
	ctx := r.Context()
	if err := ctx.Err(); err != nil {
		s.writeError(w, err)
		return
	}
	page, err := parsePageParam(r)
	if err != nil {
		response.Error(w, http.StatusBadRequest)
		return
	}

	if sec.Items != nil {
		items, err := sec.Items(ctx)
		if err != nil {
			s.writeError(w, err)
			return
		}
		if err := ctx.Err(); err != nil {
			s.writeError(w, err)
			return
		}
		total := len(items)
		if total == 0 {
			if page == 1 {
				s.writeURLSet(w, r, nil)
				return
			}
			response.Error(w, http.StatusNotFound)
			return
		}
		pages := pageCount(total, s.maxURLs)
		if page > pages {
			response.Error(w, http.StatusNotFound)
			return
		}
		start := (page - 1) * s.maxURLs
		end := min(start+s.maxURLs, total)
		s.writeURLSet(w, r, items[start:end])
		return
	}

	total, err := sec.Count(ctx)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if err := ctx.Err(); err != nil {
		s.writeError(w, err)
		return
	}
	if total < 0 {
		response.Error(w, http.StatusInternalServerError)
		return
	}
	if total == 0 {
		if page == 1 {
			s.writeURLSet(w, r, nil)
			return
		}
		response.Error(w, http.StatusNotFound)
		return
	}
	pages := pageCount(total, s.maxURLs)
	if page > pages {
		response.Error(w, http.StatusNotFound)
		return
	}
	offset := (page - 1) * s.maxURLs
	items, err := sec.Page(ctx, offset, s.maxURLs)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if err := ctx.Err(); err != nil {
		s.writeError(w, err)
		return
	}
	if len(items) > s.maxURLs {
		response.Error(w, http.StatusInternalServerError)
		return
	}
	s.writeURLSet(w, r, items)
}

func parsePageParam(r *http.Request) (int, error) {
	values, ok := r.URL.Query()["page"]
	if !ok {
		return 1, nil
	}
	if len(values) != 1 || values[0] == "" {
		return 0, errors.New("invalid page parameter")
	}
	n, err := strconv.Atoi(values[0])
	if err != nil || n < 1 {
		return 0, errors.New("invalid page parameter")
	}
	return n, nil
}

func sectionTotal(ctx context.Context, sec Section) (int, error) {
	if sec.Items != nil {
		items, err := sec.Items(ctx)
		if err != nil {
			return 0, err
		}
		return len(items), nil
	}
	return sec.Count(ctx)
}

func pageCount(total, maxURLs int) int {
	if total <= 0 {
		return 0
	}
	return (total + maxURLs - 1) / maxURLs
}

func (s *Site) writeURLSet(w http.ResponseWriter, r *http.Request, items []Item) {
	const start = xml.Header + `<urlset xmlns="` + Namespace + `">`
	const end = "</urlset>\n"
	// Estimate the document size during validation. Allow a little room for
	// escaping and common priority values. Longer values can grow the buffer.
	size := len(start) + len(end)
	for _, item := range items {
		if err := item.Validate(); err != nil {
			response.Error(w, http.StatusInternalServerError)
			return
		}
		size += len("<url><loc></loc></url>") + len(s.xmlBaseURL) + len(item.Path) + 4
		if !item.LastMod.IsZero() {
			size += len("<lastmod>2006-01-02T15:04:05Z</lastmod>")
		}
		if item.ChangeFreq != "" {
			size += len("<changefreq></changefreq>") + len(item.ChangeFreq)
		}
		if item.Priority > 0 {
			size += len("<priority>0.75</priority>")
		}
	}

	var buf bytes.Buffer
	buf.Grow(size)
	buf.WriteString(start)
	var path []byte
	for _, item := range items {
		buf.WriteString("<url><loc>")
		buf.WriteString(s.xmlBaseURL)
		path = append(path[:0], item.Path...)
		_ = xml.EscapeText(&buf, path)
		buf.WriteString("</loc>")
		if !item.LastMod.IsZero() {
			buf.WriteString("<lastmod>")
			buf.Write(item.LastMod.UTC().AppendFormat(buf.AvailableBuffer(), time.RFC3339))
			buf.WriteString("</lastmod>")
		}
		if item.ChangeFreq != "" {
			buf.WriteString("<changefreq>")
			buf.WriteString(string(item.ChangeFreq)) // Validated enum.
			buf.WriteString("</changefreq>")
		}
		if item.Priority > 0 {
			buf.WriteString("<priority>")
			if item.Priority == 1 {
				buf.WriteString("1.0")
			} else {
				buf.Write(strconv.AppendFloat(buf.AvailableBuffer(), item.Priority, 'f', -1, 64))
			}
			buf.WriteString("</priority>")
		}
		buf.WriteString("</url>")
	}
	buf.WriteString(end)
	s.writeXML(w, r, buf.Bytes())
}

func (s *Site) writeIndex(w http.ResponseWriter, r *http.Request, pages []int) {
	const start = xml.Header + `<sitemapindex xmlns="` + Namespace + `">`
	const end = "</sitemapindex>\n"
	size := len(start) + len(end)
	for i, count := range pages {
		const overhead = len("<sitemap><loc>/sitemap-.xml?page=50000</loc></sitemap>")
		size += count * (overhead + len(s.xmlBaseURL) + len(s.sections[i].Name))
	}
	var buf bytes.Buffer
	buf.Grow(size)
	buf.WriteString(start)
	for i, count := range pages {
		for page := 1; page <= count; page++ {
			buf.WriteString("<sitemap><loc>")
			buf.WriteString(s.xmlBaseURL)
			buf.WriteString("/sitemap-")
			buf.WriteString(s.sections[i].Name) // Restricted to [a-z0-9_-].
			buf.WriteString(".xml")
			if count > 1 {
				buf.WriteString("?page=")
				buf.Write(strconv.AppendInt(buf.AvailableBuffer(), int64(page), 10))
			}
			buf.WriteString("</loc></sitemap>")
		}
	}
	buf.WriteString(end)
	s.writeXML(w, r, buf.Bytes())
}

func (s *Site) writeXML(w http.ResponseWriter, r *http.Request, body []byte) {
	if err := r.Context().Err(); err != nil {
		s.writeError(w, err)
		return
	}
	h := w.Header()
	h.Set("Cache-Control", s.cacheControl)
	if response.CheckPreconditions(w, r, response.Preconditions{ETag: response.ETag(body)}) {
		return
	}
	h.Set("Content-Type", "application/xml; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(body)
}

func (s *Site) writeError(w http.ResponseWriter, err error) {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		response.Error(w, http.StatusServiceUnavailable)
		return
	}
	response.Error(w, http.StatusInternalServerError)
}

func moduleVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "v0.0.0"
	}
	if info.Main.Path == modulePath && semver.IsValid(info.Main.Version) {
		return info.Main.Version
	}
	for _, dep := range info.Deps {
		if dep.Path == modulePath && semver.IsValid(dep.Version) {
			return dep.Version
		}
	}
	return "v0.0.0"
}

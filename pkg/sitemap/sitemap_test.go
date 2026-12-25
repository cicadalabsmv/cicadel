package sitemap_test

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/response"
	"github.com/cicadalabsmv/cicadel/pkg/sitemap"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

type parsedURLSet struct {
	XMLName xml.Name    `xml:"urlset"`
	Xmlns   string      `xml:"xmlns,attr"`
	URLs    []parsedURL `xml:"url"`
}

type parsedURL struct {
	Loc        string `xml:"loc"`
	LastMod    string `xml:"lastmod"`
	ChangeFreq string `xml:"changefreq"`
	Priority   string `xml:"priority"`
}

type parsedIndex struct {
	XMLName  xml.Name        `xml:"sitemapindex"`
	Xmlns    string          `xml:"xmlns,attr"`
	Sitemaps []parsedSitemap `xml:"sitemap"`
}

type parsedSitemap struct {
	Loc string `xml:"loc"`
}

func TestChangeFreqValid(t *testing.T) {
	valid := []sitemap.ChangeFreq{
		sitemap.Always, sitemap.Hourly, sitemap.Daily,
		sitemap.Weekly, sitemap.Monthly, sitemap.Yearly, sitemap.Never,
	}
	for _, cf := range valid {
		if !cf.Valid() {
			t.Errorf("ChangeFreq(%q).Valid() = false, want true", cf)
		}
	}
	for _, bad := range []sitemap.ChangeFreq{"", "DAILY", "sometimes", "daily "} {
		if bad.Valid() {
			t.Errorf("ChangeFreq(%q).Valid() = true, want false", bad)
		}
	}
}

func TestNewValidation(t *testing.T) {
	okSection := sitemap.Section{
		Name:  "posts",
		Items: func(context.Context) ([]sitemap.Item, error) { return nil, nil },
	}
	cases := []struct {
		name string
		cfg  sitemap.Config
	}{
		{"empty base url", sitemap.Config{Sections: []sitemap.Section{okSection}}},
		{"ftp scheme", sitemap.Config{BaseURL: "ftp://example.com", Sections: []sitemap.Section{okSection}}},
		{"javascript scheme", sitemap.Config{BaseURL: "javascript:alert(1)", Sections: []sitemap.Section{okSection}}},
		{"missing host", sitemap.Config{BaseURL: "https://", Sections: []sitemap.Section{okSection}}},
		{"port without host", sitemap.Config{BaseURL: "https://:8080", Sections: []sitemap.Section{okSection}}},
		{"base with slash path", sitemap.Config{BaseURL: "https://example.com/", Sections: []sitemap.Section{okSection}}},
		{"base with path", sitemap.Config{BaseURL: "https://example.com/blog", Sections: []sitemap.Section{okSection}}},
		{"base with query", sitemap.Config{BaseURL: "https://example.com?a=1", Sections: []sitemap.Section{okSection}}},
		{"base with fragment", sitemap.Config{BaseURL: "https://example.com#x", Sections: []sitemap.Section{okSection}}},
		{"base with credentials", sitemap.Config{BaseURL: "https://user:pass@example.com", Sections: []sitemap.Section{okSection}}},
		{"base with newline", sitemap.Config{BaseURL: "https://example.com\n", Sections: []sitemap.Section{okSection}}},
		{"no sections", sitemap.Config{BaseURL: "https://example.com"}},
		{"invalid section uppercase", sitemap.Config{BaseURL: "https://example.com", Sections: []sitemap.Section{{Name: "Posts", Items: okSection.Items}}}},
		{"invalid section digit", sitemap.Config{BaseURL: "https://example.com", Sections: []sitemap.Section{{Name: "1posts", Items: okSection.Items}}}},
		{"invalid section slash", sitemap.Config{BaseURL: "https://example.com", Sections: []sitemap.Section{{Name: "a/b", Items: okSection.Items}}}},
		{"duplicate section", sitemap.Config{BaseURL: "https://example.com", Sections: []sitemap.Section{okSection, okSection}}},
		{"neither Items nor Count/Page", sitemap.Config{BaseURL: "https://example.com", Sections: []sitemap.Section{{Name: "posts"}}}},
		{"only Count", sitemap.Config{BaseURL: "https://example.com", Sections: []sitemap.Section{{Name: "posts", Count: func(context.Context) (int, error) { return 0, nil }}}}},
		{"only Page", sitemap.Config{BaseURL: "https://example.com", Sections: []sitemap.Section{{Name: "posts", Page: func(context.Context, int, int) ([]sitemap.Item, error) { return nil, nil }}}}},
		{"both Items and Count/Page", sitemap.Config{BaseURL: "https://example.com", Sections: []sitemap.Section{{
			Name:  "posts",
			Items: okSection.Items,
			Count: func(context.Context) (int, error) { return 0, nil },
			Page:  func(context.Context, int, int) ([]sitemap.Item, error) { return nil, nil },
		}}}},
		{"negative MaxURLs", sitemap.Config{BaseURL: "https://example.com", Sections: []sitemap.Section{okSection}, MaxURLs: -1}},
		{"MaxURLs above 50000", sitemap.Config{BaseURL: "https://example.com", Sections: []sitemap.Section{okSection}, MaxURLs: 50001}},
		{"CacheControl CRLF", sitemap.Config{BaseURL: "https://example.com", Sections: []sitemap.Section{okSection}, CacheControl: "public\r\nX-Evil: 1"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := sitemap.New(tc.cfg); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}

	if _, err := sitemap.New(sitemap.Config{
		BaseURL:  "HTTP://Example.COM:8080",
		Sections: []sitemap.Section{okSection},
		MaxURLs:  50000,
	}); err != nil {
		t.Fatalf("expected valid config, got %v", err)
	}
}

func TestSingleSectionURLSetAndHeaders(t *testing.T) {
	loc := time.FixedZone("UTC+5", 5*3600)
	ts := time.Date(2026, 11, 20, 15, 30, 0, 0, loc)
	site, err := sitemap.New(sitemap.Config{
		BaseURL: "https://example.com",
		Sections: []sitemap.Section{{
			Name: "pages",
			Items: func(context.Context) ([]sitemap.Item, error) {
				return []sitemap.Item{
					{Path: "/", LastMod: ts, ChangeFreq: sitemap.Daily, Priority: 1.0},
					{Path: "/about", Priority: 0.75},
					{Path: "/contact"},
				}, nil
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	site.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "application/xml; charset=utf-8" {
		t.Fatalf("Content-Type = %q", got)
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != sitemap.DefaultCacheControl {
		t.Fatalf("Cache-Control = %q", got)
	}
	body := rec.Body.String()
	if !strings.HasPrefix(body, xml.Header) {
		t.Fatalf("missing XML declaration: %s", body)
	}
	var set parsedURLSet
	if err := xml.Unmarshal(rec.Body.Bytes(), &set); err != nil {
		t.Fatalf("unmarshal xml: %v\n%s", err, body)
	}
	if set.Xmlns != sitemap.Namespace || len(set.URLs) != 3 {
		t.Fatalf("unexpected urlset: %+v", set)
	}
	if set.URLs[0].Loc != "https://example.com/" || set.URLs[0].LastMod != "2026-11-20T10:30:00Z" || set.URLs[0].ChangeFreq != "daily" || set.URLs[0].Priority != "1.0" {
		t.Fatalf("url[0] = %+v", set.URLs[0])
	}
	if set.URLs[1].Loc != "https://example.com/about" || set.URLs[1].LastMod != "" || set.URLs[1].ChangeFreq != "" || set.URLs[1].Priority != "0.75" {
		t.Fatalf("url[1] = %+v", set.URLs[1])
	}
	if set.URLs[2].Loc != "https://example.com/contact" || set.URLs[2].Priority != "" {
		t.Fatalf("url[2] = %+v", set.URLs[2])
	}

	// HEAD returns same headers with empty body.
	headRec := httptest.NewRecorder()
	site.ServeHTTP(headRec, httptest.NewRequest(http.MethodHead, "/sitemap.xml", nil))
	if headRec.Code != http.StatusOK || headRec.Body.Len() != 0 {
		t.Fatalf("HEAD status=%d bodyLen=%d", headRec.Code, headRec.Body.Len())
	}
	if headRec.Header().Get("Content-Type") != "application/xml; charset=utf-8" ||
		headRec.Header().Get("Content-Length") != rec.Header().Get("Content-Length") {
		t.Fatalf("HEAD headers mismatch: %v vs %v", headRec.Header(), rec.Header())
	}

	// POST is not allowed.
	postRec := httptest.NewRecorder()
	site.ServeHTTP(postRec, httptest.NewRequest(http.MethodPost, "/sitemap.xml", nil))
	if postRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST status = %d, want 405", postRec.Code)
	}
}

func TestSingleSectionPaginatedAndMultiSectionIndex(t *testing.T) {
	var pageCalls atomic.Int32
	site, err := sitemap.New(sitemap.Config{
		BaseURL:      "https://example.com",
		MaxURLs:      2,
		CacheControl: "public, max-age=60",
		Sections: []sitemap.Section{{
			Name: "articles",
			Count: func(context.Context) (int, error) {
				return 5, nil
			},
			Page: func(_ context.Context, offset, limit int) ([]sitemap.Item, error) {
				pageCalls.Add(1)
				var out []sitemap.Item
				for i := offset; i < offset+limit && i < 5; i++ {
					out = append(out, sitemap.Item{Path: fmt.Sprintf("/articles/%d", i+1)})
				}
				return out, nil
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Index must not invoke Page for Count/Page sections.
	rec := httptest.NewRecorder()
	site.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("index status = %d", rec.Code)
	}
	if pageCalls.Load() != 0 {
		t.Fatalf("Page called %d times during sitemapindex generation", pageCalls.Load())
	}
	if got := rec.Header().Get("Cache-Control"); got != "public, max-age=60" {
		t.Fatalf("Cache-Control = %q", got)
	}
	var idx parsedIndex
	if err := xml.Unmarshal(rec.Body.Bytes(), &idx); err != nil {
		t.Fatalf("unmarshal index: %v\n%s", err, rec.Body.String())
	}
	if idx.Xmlns != sitemap.Namespace || len(idx.Sitemaps) != 3 {
		t.Fatalf("unexpected index: %+v", idx)
	}

	// Follow every sitemap link in the index and collect all URLs.
	var collected []string
	for _, sm := range idx.Sitemaps {
		target := strings.TrimPrefix(sm.Loc, "https://example.com")
		r := httptest.NewRecorder()
		site.ServeHTTP(r, httptest.NewRequest(http.MethodGet, target, nil))
		if r.Code != http.StatusOK {
			t.Fatalf("GET %s = %d", target, r.Code)
		}
		var set parsedURLSet
		if err := xml.Unmarshal(r.Body.Bytes(), &set); err != nil {
			t.Fatalf("unmarshal %s: %v", target, err)
		}
		for _, u := range set.URLs {
			collected = append(collected, u.Loc)
		}
	}
	if len(collected) != 5 || collected[0] != "https://example.com/articles/1" || collected[4] != "https://example.com/articles/5" {
		t.Fatalf("collected = %v", collected)
	}

	// Error paths: unknown section, out-of-range page, malformed page.
	for _, tc := range []struct {
		path string
		want int
	}{
		{"/sitemap-unknown.xml", http.StatusNotFound},
		{"/sitemap-articles.xml?page=4", http.StatusNotFound},
		{"/sitemap-articles.xml?page=0", http.StatusBadRequest},
		{"/sitemap-articles.xml?page=-2", http.StatusBadRequest},
		{"/sitemap-articles.xml?page=abc", http.StatusBadRequest},
		{"/sitemap-articles.xml?page=", http.StatusBadRequest},
		{"/sitemap-articles.xml?page=1&page=2", http.StatusBadRequest},
	} {
		r := httptest.NewRecorder()
		site.ServeHTTP(r, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if r.Code != tc.want {
			t.Errorf("GET %s = %d, want %d", tc.path, r.Code, tc.want)
		}
	}
}

func TestMultiSectionAndEmptySection(t *testing.T) {
	site, err := sitemap.New(sitemap.Config{
		BaseURL: "https://example.com",
		MaxURLs: 2,
		Sections: []sitemap.Section{
			{
				Name: "static",
				Items: func(context.Context) ([]sitemap.Item, error) {
					return []sitemap.Item{{Path: "/"}, {Path: "/pricing"}, {Path: "/faq"}}, nil
				},
			},
			{
				Name:  "empty",
				Items: func(context.Context) ([]sitemap.Item, error) { return nil, nil },
			},
			{
				Name:  "blog",
				Count: func(context.Context) (int, error) { return 1, nil },
				Page: func(context.Context, int, int) ([]sitemap.Item, error) {
					return []sitemap.Item{{Path: "/blog/hello"}}, nil
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	site.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	var idx parsedIndex
	if err := xml.Unmarshal(rec.Body.Bytes(), &idx); err != nil {
		t.Fatal(err)
	}
	// static has 2 pages, empty has 0 (omitted), blog has 1 page => 3 entries.
	if len(idx.Sitemaps) != 3 {
		t.Fatalf("sitemaps = %+v", idx.Sitemaps)
	}
	if idx.Sitemaps[0].Loc != "https://example.com/sitemap-static.xml?page=1" ||
		idx.Sitemaps[1].Loc != "https://example.com/sitemap-static.xml?page=2" ||
		idx.Sitemaps[2].Loc != "https://example.com/sitemap-blog.xml" {
		t.Fatalf("unexpected locs: %+v", idx.Sitemaps)
	}

	// Page 2 of Items section returns only the 3rd item.
	p2 := httptest.NewRecorder()
	site.ServeHTTP(p2, httptest.NewRequest(http.MethodGet, "/sitemap-static.xml?page=2", nil))
	if p2.Code != http.StatusOK {
		t.Fatalf("page 2 status = %d", p2.Code)
	}
	var set parsedURLSet
	if err := xml.Unmarshal(p2.Body.Bytes(), &set); err != nil {
		t.Fatal(err)
	}
	if len(set.URLs) != 1 || set.URLs[0].Loc != "https://example.com/faq" {
		t.Fatalf("page 2 urls = %+v", set.URLs)
	}

	// Empty section page 1 returns empty urlset; page 2 returns 404.
	empty1 := httptest.NewRecorder()
	site.ServeHTTP(empty1, httptest.NewRequest(http.MethodGet, "/sitemap-empty.xml", nil))
	if empty1.Code != http.StatusOK {
		t.Fatalf("empty page 1 status = %d", empty1.Code)
	}
	empty2 := httptest.NewRecorder()
	site.ServeHTTP(empty2, httptest.NewRequest(http.MethodGet, "/sitemap-empty.xml?page=2", nil))
	if empty2.Code != http.StatusNotFound {
		t.Fatalf("empty page 2 status = %d, want 404", empty2.Code)
	}
}

func TestXMLEscapingAndInvalidItemsRejected(t *testing.T) {
	injectedPath := `/search?q=a&b=<tag>&c="d"&e='f'`
	site, err := sitemap.New(sitemap.Config{
		BaseURL: "https://example.com",
		Sections: []sitemap.Section{{
			Name: "search",
			Items: func(context.Context) ([]sitemap.Item, error) {
				return []sitemap.Item{{Path: injectedPath}}, nil
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	site.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "<tag>") {
		t.Fatalf("unescaped XML tag in output: %s", rec.Body.String())
	}
	var set parsedURLSet
	if err := xml.Unmarshal(rec.Body.Bytes(), &set); err != nil {
		t.Fatalf("unmarshal escaped xml: %v", err)
	}
	if len(set.URLs) != 1 || set.URLs[0].Loc != "https://example.com"+injectedPath {
		t.Fatalf("decoded loc = %q, want %q", set.URLs[0].Loc, "https://example.com"+injectedPath)
	}

	badItems := []struct {
		name string
		item sitemap.Item
	}{
		{"external url", sitemap.Item{Path: "https://evil.test/pwn"}},
		{"protocol relative", sitemap.Item{Path: "//evil.test/pwn"}},
		{"relative path", sitemap.Item{Path: "posts/1"}},
		{"backslash", sitemap.Item{Path: `/\evil.test`}},
		{"control char", sitemap.Item{Path: "/a\nb"}},
		{"invalid utf8", sitemap.Item{Path: "/\xff"}},
		{"bad changefreq", sitemap.Item{Path: "/ok", ChangeFreq: "sometimes"}},
		{"negative priority", sitemap.Item{Path: "/ok", Priority: -0.1}},
		{"priority > 1", sitemap.Item{Path: "/ok", Priority: 1.1}},
		{"priority NaN", sitemap.Item{Path: "/ok", Priority: math.NaN()}},
		{"priority Inf", sitemap.Item{Path: "/ok", Priority: math.Inf(1)}},
	}
	for _, tc := range badItems {
		t.Run(tc.name, func(t *testing.T) {
			s, err := sitemap.New(sitemap.Config{
				BaseURL: "https://example.com",
				Sections: []sitemap.Section{{
					Name:  "bad",
					Items: func(context.Context) ([]sitemap.Item, error) { return []sitemap.Item{tc.item}, nil },
				}},
			})
			if err != nil {
				t.Fatal(err)
			}
			w := httptest.NewRecorder()
			s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil))
			if w.Code != http.StatusInternalServerError {
				t.Fatalf("status = %d, want 500", w.Code)
			}
			if w.Header().Get("Cache-Control") != "" {
				t.Fatalf("error response set Cache-Control: %q", w.Header().Get("Cache-Control"))
			}
		})
	}
}

func TestCallbackErrorsAndCancellation(t *testing.T) {
	site, err := sitemap.New(sitemap.Config{
		BaseURL: "https://example.com",
		MaxURLs: 2,
		Sections: []sitemap.Section{{
			Name: "broken",
			Items: func(ctx context.Context) ([]sitemap.Item, error) {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				return nil, errors.New("secret database details")
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Internal error does not leak message.
	rec := httptest.NewRecorder()
	site.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil))
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "secret") {
		t.Fatalf("status=%d body=%q", rec.Code, rec.Body.String())
	}

	// Canceled context fails with 503 and no XML.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	crec := httptest.NewRecorder()
	site.ServeHTTP(crec, httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil).WithContext(ctx))
	if crec.Code != http.StatusServiceUnavailable || strings.Contains(crec.Body.String(), "<urlset") {
		t.Fatalf("canceled status=%d body=%q", crec.Code, crec.Body.String())
	}

	// Page returning more items than MaxURLs fails closed.
	overflow, err := sitemap.New(sitemap.Config{
		BaseURL: "https://example.com",
		MaxURLs: 1,
		Sections: []sitemap.Section{{
			Name:  "over",
			Count: func(context.Context) (int, error) { return 1, nil },
			Page: func(context.Context, int, int) ([]sitemap.Item, error) {
				return []sitemap.Item{{Path: "/a"}, {Path: "/b"}}, nil
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	orec := httptest.NewRecorder()
	overflow.ServeHTTP(orec, httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil))
	if orec.Code != http.StatusInternalServerError {
		t.Fatalf("overflow status = %d, want 500", orec.Code)
	}
}

func TestAppIntegrationCoexistsWithWildcardRoutesAndConcurrentRequests(t *testing.T) {
	site, err := sitemap.New(sitemap.Config{
		BaseURL: "https://example.com",
		MaxURLs: 2,
		Sections: []sitemap.Section{
			{
				Name: "pages",
				Items: func(context.Context) ([]sitemap.Item, error) {
					return []sitemap.Item{{Path: "/"}, {Path: "/about"}, {Path: "/terms"}}, nil
				},
			},
			{
				Name:  "posts",
				Count: func(context.Context) (int, error) { return 2, nil },
				Page: func(_ context.Context, offset, limit int) ([]sitemap.Item, error) {
					return []sitemap.Item{{Path: "/posts/1"}, {Path: "/posts/2"}}, nil
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	hostApp := cicadel.App{
		Name: "web",
		Routes: []urls.Route{
			urls.Path(http.MethodGet, "/{slug}", "web:page", func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte("page:" + r.PathValue("slug")))
			}),
		},
	}
	app := apptest.New(t, apptest.Settings(), []cicadel.App{site.App(), hostApp})

	var wg sync.WaitGroup
	paths := []string{"/sitemap.xml", "/sitemap-pages.xml?page=1", "/sitemap-pages.xml?page=2", "/sitemap-posts.xml", "/hello"}
	for range 20 {
		for _, p := range paths {
			wg.Go(func() {
				req := httptest.NewRequest(http.MethodGet, p, nil)
				req.Host = "testserver"
				rec := httptest.NewRecorder()
				app.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					t.Errorf("GET %s = %d", p, rec.Code)
				}
			})
		}
	}
	wg.Wait()
}

func FuzzSitemapItem(f *testing.F) {
	f.Add("/", "daily", 0.8)
	f.Add("/articles/hello?a=1&b=<script>", "weekly", 1.0)
	f.Add("https://evil.test/x", "daily", 0.5)
	f.Add("//evil.test/x", "daily", 0.5)
	f.Add(`/\evil.test`, "", 0.0)
	f.Add("/bad\npath", "invalid", -1.0)
	f.Add("/ok", "never", 2.0)

	f.Fuzz(func(t *testing.T, path, freq string, priority float64) {
		item := sitemap.Item{
			Path:       path,
			ChangeFreq: sitemap.ChangeFreq(freq),
			Priority:   priority,
		}
		err := item.Validate()
		if !response.LocalPath(path) && err == nil {
			t.Fatalf("accepted non-local path %q", path)
		}
		if (math.IsNaN(priority) || math.IsInf(priority, 0) || priority < 0 || priority > 1) && err == nil {
			t.Fatalf("accepted invalid priority %v", priority)
		}
		if freq != "" && !sitemap.ChangeFreq(freq).Valid() && err == nil {
			t.Fatalf("accepted invalid changefreq %q", freq)
		}
		if err != nil {
			return
		}
		site, sErr := sitemap.New(sitemap.Config{
			BaseURL: "https://example.com",
			Sections: []sitemap.Section{{
				Name:  "fuzz",
				Items: func(context.Context) ([]sitemap.Item, error) { return []sitemap.Item{item}, nil },
			}},
		})
		if sErr != nil {
			t.Fatal(sErr)
		}
		rec := httptest.NewRecorder()
		site.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("valid item %+v failed to render: %d", item, rec.Code)
		}
		var set parsedURLSet
		if uErr := xml.Unmarshal(rec.Body.Bytes(), &set); uErr != nil {
			t.Fatalf("rendered invalid XML for %+v: %v\n%s", item, uErr, rec.Body.String())
		}
		if len(set.URLs) != 1 || set.URLs[0].Loc != "https://example.com"+path {
			t.Fatalf("loc round-trip mismatch: got %q, want %q", set.URLs[0].Loc, "https://example.com"+path)
		}
	})
}

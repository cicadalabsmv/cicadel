package sitemap_test

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/response"
	"github.com/cicadalabsmv/cicadel/pkg/sitemap"
)

func TestXMLAndConditionalRequests(t *testing.T) {
	items := []sitemap.Item{
		{
			Path:       `/search?q=élan&b=<tag>&c="d"&e='f'`,
			LastMod:    time.Date(2026, 1, 2, 5, 0, 0, 123, time.FixedZone("UTC+5", 5*3600)),
			ChangeFreq: sitemap.Daily,
			Priority:   1,
		},
		{Path: "/about", Priority: 0.0000001},
		{Path: "/"},
	}
	const cacheControl = "public, max-age=60"
	site, err := sitemap.New(sitemap.Config{
		BaseURL: "https://a&b.example", MaxURLs: 2, CacheControl: cacheControl,
		Sections: []sitemap.Section{{
			Name:  "pages",
			Items: func(context.Context) ([]sitemap.Item, error) { return items, nil },
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ path, want string }{
		{"/sitemap.xml", xml.Header + `<sitemapindex xmlns="` + sitemap.Namespace + `">` +
			`<sitemap><loc>https://a&amp;b.example/sitemap-pages.xml?page=1</loc></sitemap>` +
			`<sitemap><loc>https://a&amp;b.example/sitemap-pages.xml?page=2</loc></sitemap></sitemapindex>` + "\n"},
		{"/sitemap-pages.xml", xml.Header + `<urlset xmlns="` + sitemap.Namespace + `">` +
			`<url><loc>https://a&amp;b.example/search?q=élan&amp;b=&lt;tag&gt;&amp;c=&#34;d&#34;&amp;e=&#39;f&#39;</loc>` +
			`<lastmod>2026-01-02T00:00:00Z</lastmod><changefreq>daily</changefreq><priority>1.0</priority></url>` +
			`<url><loc>https://a&amp;b.example/about</loc><priority>0.0000001</priority></url></urlset>` + "\n"},
		{"/sitemap-pages.xml?page=2", xml.Header + `<urlset xmlns="` + sitemap.Namespace + `">` +
			`<url><loc>https://a&amp;b.example/</loc></url></urlset>` + "\n"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			tag := response.ETag([]byte(tc.want))
			for _, method := range []string{http.MethodGet, http.MethodHead} {
				for _, match := range []string{"", `"stale"`, "*", `"other", W/` + tag} {
					r := httptest.NewRequest(method, tc.path, nil)
					r.Header.Set("If-None-Match", match)
					rec := httptest.NewRecorder()
					site.ServeHTTP(rec, r)
					h := rec.Result().Header
					if h.Get("ETag") != tag || h.Get("Cache-Control") != cacheControl {
						t.Fatalf("%s match=%q: headers %v, body %s", method, match, h, rec.Body.String())
					}
					if match == "*" || strings.Contains(match, tag) {
						if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 || h.Get("Content-Length") != "" {
							t.Fatalf("%s match=%q: expected empty 304, got %d %v %s", method, match, rec.Code, h, rec.Body.String())
						}
						continue
					}
					want := tc.want
					if method == http.MethodHead {
						want = ""
					}
					if rec.Code != http.StatusOK || h.Get("Content-Length") != strconv.Itoa(len(tc.want)) || rec.Body.String() != want {
						t.Fatalf("%s match=%q: got %d %v %s", method, match, rec.Code, h, rec.Body.String())
					}
				}
			}
		})
	}

	// Even a wildcard validator must not suppress a late validation failure.
	items[1].Path = "//external"
	req := httptest.NewRequest(http.MethodGet, "/sitemap-pages.xml", nil)
	req.Header.Set("If-None-Match", "*")
	rec := httptest.NewRecorder()
	site.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError || rec.Header().Get("ETag") != "" || rec.Header().Get("Cache-Control") != "" || strings.Contains(rec.Body.String(), "<urlset") {
		t.Fatalf("invalid item: %d %v %s", rec.Code, rec.Header(), rec.Body.String())
	}
}

func TestIndexBoundedConcurrencyAndCancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var calls, finished atomic.Int32
	sections := make([]sitemap.Section, 12)
	for i := range sections {
		sections[i] = sitemap.Section{
			Name: fmt.Sprintf("s%d", i),
			Count: func(ctx context.Context) (int, error) {
				if calls.Add(1) == 4 {
					cancel()
				}
				<-ctx.Done()
				finished.Add(1)
				return 0, ctx.Err()
			},
			Page: func(context.Context, int, int) ([]sitemap.Item, error) { panic("unexpected Page") },
		}
	}
	site, err := sitemap.New(sitemap.Config{BaseURL: "https://example.com", Sections: sections})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	site.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/sitemap.xml", nil))
	if rec.Code != http.StatusServiceUnavailable || calls.Load() != 4 || finished.Load() != 4 {
		t.Fatalf("status=%d calls=%d finished=%d", rec.Code, calls.Load(), finished.Load())
	}
}

func TestIndexErrorOrderAndCleanup(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	started := make(chan struct{})
	later := make(chan struct{})
	var canceled atomic.Bool
	site, err := sitemap.New(sitemap.Config{
		BaseURL: "https://example.com",
		Sections: []sitemap.Section{
			{Name: "first", Items: func(ctx context.Context) ([]sitemap.Item, error) {
				select {
				case <-later:
					return nil, errors.New("secret database error")
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}},
			{Name: "second", Items: func(ctx context.Context) ([]sitemap.Item, error) {
				select {
				case <-started:
					close(later)
					return nil, context.DeadlineExceeded
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}},
			{Name: "third", Items: func(ctx context.Context) ([]sitemap.Item, error) {
				close(started)
				<-ctx.Done()
				canceled.Store(true)
				return nil, ctx.Err()
			}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	site.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/sitemap.xml", nil))
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "secret") || rec.Header().Get("ETag") != "" {
		t.Fatalf("unexpected error response: %d %v %s", rec.Code, rec.Header(), rec.Body.String())
	}
	if !canceled.Load() || ctx.Err() != nil {
		t.Fatalf("outstanding count did not stop promptly: canceled=%t ctx=%v", canceled.Load(), ctx.Err())
	}
}

func TestIndexMultipleWindows(t *testing.T) {
	sections := make([]sitemap.Section, 9)
	for i := range sections {
		sections[i] = sitemap.Section{
			Name:  fmt.Sprintf("s%d", i),
			Count: func(context.Context) (int, error) { return i % 2, nil },
			Page:  func(context.Context, int, int) ([]sitemap.Item, error) { panic("unexpected Page") },
		}
	}
	site, err := sitemap.New(sitemap.Config{BaseURL: "https://example.com", Sections: sections})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	site.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil))
	var idx parsedIndex
	if err := xml.Unmarshal(rec.Body.Bytes(), &idx); err != nil {
		t.Fatal(err)
	}
	if len(idx.Sitemaps) != 4 {
		t.Fatalf("unexpected index: %+v", idx)
	}
	for i, entry := range idx.Sitemaps {
		if want := fmt.Sprintf("https://example.com/sitemap-s%d.xml", 2*i+1); entry.Loc != want {
			t.Fatalf("entry %d = %q, want %q", i, entry.Loc, want)
		}
	}
}

func TestIndexPropagatesCallbackPanicToHandler(t *testing.T) {
	site, err := sitemap.New(sitemap.Config{
		BaseURL: "https://example.com",
		Sections: []sitemap.Section{
			{Name: "first", Items: func(context.Context) ([]sitemap.Item, error) { return nil, nil }},
			{Name: "second", Items: func(context.Context) ([]sitemap.Item, error) { panic("callback panic") }},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if got := recover(); got != "callback panic" {
			t.Fatalf("recovered %v, want callback panic", got)
		}
	}()
	site.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil))
}

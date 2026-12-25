package response

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestETagAndWeakETag(t *testing.T) {
	e := ETag([]byte("hello"))
	if !strings.HasPrefix(e, `"`) || !strings.HasSuffix(e, `"`) || len(e) != 66 {
		t.Fatalf("unexpected strong ETag: %q", e)
	}
	w := WeakETag([]byte("hello"))
	if w != "W/"+e {
		t.Fatalf("unexpected weak ETag: got %q want %q", w, "W/"+e)
	}
	if ETag([]byte("hello")) != ETag([]byte("hello")) {
		t.Fatal("ETag not deterministic")
	}
	if ETag([]byte("hello")) == ETag([]byte("world")) {
		t.Fatal("distinct payloads produced identical ETag")
	}
}

func TestMatchETag(t *testing.T) {
	cases := []struct {
		name   string
		header string
		etag   string
		strong bool
		want   bool
	}{
		{"strong exact", `"abc"`, `"abc"`, true, true},
		{"strong mismatch", `"abc"`, `"def"`, true, false},
		{"strong rejects weak header", `W/"abc"`, `"abc"`, true, false},
		{"strong rejects weak target", `"abc"`, `W/"abc"`, true, false},
		{"strong rejects both weak", `W/"abc"`, `W/"abc"`, true, false},
		{"weak matches strong+strong", `"abc"`, `"abc"`, false, true},
		{"weak matches weak header", `W/"abc"`, `"abc"`, false, true},
		{"weak matches weak target", `"abc"`, `W/"abc"`, false, true},
		{"weak matches both weak", `W/"abc"`, `W/"abc"`, false, true},
		{"weak mismatch", `W/"abc"`, `W/"def"`, false, false},
		{"list match", `"a", "b", "c"`, `"b"`, true, true},
		{"list match weak", `W/"a", "b"`, `W/"a"`, false, true},
		{"list empty elements", `, , "a" , , "b" ,`, `"b"`, true, true},
		{"comma inside opaque tag", `"a,b", "c"`, `"a,b"`, true, true},
		{"comma inside opaque tag no false split", `"a,b"`, `"a"`, true, false},
		{"empty opaque tag", `""`, `""`, true, true},
		{"wildcard strong", `*`, `"abc"`, true, true},
		{"wildcard weak tag", `*`, `W/"abc"`, true, true},
		{"wildcard with spaces", "  * \t ", `"abc"`, false, true},
		{"wildcard rejects invalid target", `*`, `invalid`, false, false},
		{"wildcard in list invalid", `*, "abc"`, `"abc"`, false, false},
		{"lowercase w prefix invalid", `w/"abc"`, `"abc"`, false, false},
		{"lowercase w target invalid", `"abc"`, `w/"abc"`, false, false},
		{"unquoted header invalid", `abc`, `"abc"`, false, false},
		{"unclosed quote invalid", `"abc`, `"abc"`, false, false},
		{"space in opaque tag invalid", `"a b"`, `"a b"`, false, false},
		{"control char in header invalid", "\"a\r\nb\"", `"a"`, false, false},
		{"missing comma between tags invalid", `"a" "b"`, `"a"`, false, false},
		{"malformed trailing element fails closed", `"a", garbage`, `"a"`, false, false},
		{"empty header", ``, `"abc"`, false, false},
		{"empty target", `"abc"`, ``, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := MatchETag(tc.header, tc.etag, tc.strong); got != tc.want {
				t.Fatalf("MatchETag(%q, %q, %v) = %v, want %v", tc.header, tc.etag, tc.strong, got, tc.want)
			}
		})
	}
}

func TestCheckPreconditionsRFC9110(t *testing.T) {
	mod := time.Date(2026, 5, 10, 12, 0, 0, 500_000_000, time.UTC) // includes sub-second
	modHTTP := mod.UTC().Format(http.TimeFormat)
	olderHTTP := mod.Add(-time.Minute).UTC().Format(http.TimeFormat)
	newerHTTP := mod.Add(time.Minute).UTC().Format(http.TimeFormat)

	strongTag := `"v1"`
	weakTag := `W/"v1"`

	run := func(method string, headers map[string]string, p Preconditions) (bool, *httptest.ResponseRecorder) {
		r := httptest.NewRequest(method, "/item", nil)
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		handled := CheckPreconditions(w, r, p)
		return handled, w
	}

	t.Run("no preconditions sets validators", func(t *testing.T) {
		handled, w := run("GET", nil, Preconditions{ETag: strongTag, LastModified: mod})
		if handled {
			t.Fatal("expected unhandled")
		}
		if w.Header().Get("ETag") != strongTag || w.Header().Get("Last-Modified") != modHTTP {
			t.Fatalf("missing validators: %v", w.Header())
		}
	})

	t.Run("If-Match strong pass and fail", func(t *testing.T) {
		handled, w := run("PUT", map[string]string{"If-Match": strongTag}, Preconditions{ETag: strongTag})
		if handled || w.Header().Get("ETag") != strongTag {
			t.Fatalf("expected pass, handled=%v code=%d", handled, w.Code)
		}
		handled, w = run("PUT", map[string]string{"If-Match": `"other"`}, Preconditions{ETag: strongTag})
		if !handled || w.Code != http.StatusPreconditionFailed {
			t.Fatalf("expected 412, handled=%v code=%d", handled, w.Code)
		}
		// Weak ETag must fail strong If-Match comparison.
		handled, w = run("PUT", map[string]string{"If-Match": weakTag}, Preconditions{ETag: strongTag})
		if !handled || w.Code != http.StatusPreconditionFailed {
			t.Fatalf("expected 412 for weak If-Match, handled=%v code=%d", handled, w.Code)
		}
		handled, w = run("PUT", map[string]string{"If-Match": strongTag}, Preconditions{ETag: weakTag})
		if !handled || w.Code != http.StatusPreconditionFailed {
			t.Fatalf("expected 412 for weak resource ETag, handled=%v code=%d", handled, w.Code)
		}
		// Wildcard If-Match succeeds when validator exists, fails when absent.
		handled, _ = run("PUT", map[string]string{"If-Match": "*"}, Preconditions{ETag: weakTag})
		if handled {
			t.Fatal("If-Match: * should pass when resource has validator")
		}
		handled, w = run("PUT", map[string]string{"If-Match": "*"}, Preconditions{})
		if !handled || w.Code != http.StatusPreconditionFailed {
			t.Fatalf("If-Match: * with no validator should 412, got %v %d", handled, w.Code)
		}
	})

	t.Run("If-Match takes precedence over If-Unmodified-Since", func(t *testing.T) {
		// If-Unmodified-Since would fail (older), but If-Match passes -> must proceed!
		handled, _ := run("PUT", map[string]string{
			"If-Match":            strongTag,
			"If-Unmodified-Since": olderHTTP,
		}, Preconditions{ETag: strongTag, LastModified: mod})
		if handled {
			t.Fatal("If-Unmodified-Since must be ignored when If-Match is present")
		}
	})

	t.Run("If-Unmodified-Since when If-Match absent", func(t *testing.T) {
		// Equal when truncated to seconds -> pass.
		handled, _ := run("PUT", map[string]string{"If-Unmodified-Since": modHTTP}, Preconditions{LastModified: mod})
		if handled {
			t.Fatal("expected pass when equal at second precision")
		}
		// Older -> 412.
		handled, w := run("PUT", map[string]string{"If-Unmodified-Since": olderHTTP}, Preconditions{LastModified: mod})
		if !handled || w.Code != http.StatusPreconditionFailed {
			t.Fatalf("expected 412, got %v %d", handled, w.Code)
		}
		// Malformed date is ignored per RFC 9110.
		handled, _ = run("PUT", map[string]string{"If-Unmodified-Since": "not-a-date"}, Preconditions{LastModified: mod})
		if handled {
			t.Fatal("malformed If-Unmodified-Since must be ignored")
		}
	})

	t.Run("If-None-Match GET/HEAD returns 304, unsafe methods return 412", func(t *testing.T) {
		for _, method := range []string{"GET", "HEAD"} {
			handled, w := run(method, map[string]string{"If-None-Match": weakTag}, Preconditions{ETag: strongTag, LastModified: mod})
			if !handled || w.Code != http.StatusNotModified {
				t.Fatalf("%s: expected 304, got %v %d", method, handled, w.Code)
			}
			if w.Header().Get("ETag") != strongTag || w.Header().Get("Last-Modified") != modHTTP {
				t.Fatalf("%s: 304 missing validators: %v", method, w.Header())
			}
		}
		for _, method := range []string{"POST", "PUT", "PATCH", "DELETE"} {
			handled, w := run(method, map[string]string{"If-None-Match": strongTag}, Preconditions{ETag: strongTag})
			if !handled || w.Code != http.StatusPreconditionFailed {
				t.Fatalf("%s: expected 412, got %v %d", method, handled, w.Code)
			}
		}
	})

	t.Run("If-None-Match takes precedence over If-Modified-Since", func(t *testing.T) {
		// If-Modified-Since would trigger 304, but If-None-Match does not match -> must NOT 304!
		handled, _ := run("GET", map[string]string{
			"If-None-Match":     `"old"`,
			"If-Modified-Since": newerHTTP,
		}, Preconditions{ETag: strongTag, LastModified: mod})
		if handled {
			t.Fatal("If-Modified-Since must be ignored when If-None-Match is present")
		}
	})

	t.Run("If-Modified-Since for GET/HEAD only, truncated to seconds", func(t *testing.T) {
		// Equal at second precision (despite 500ms in mod) -> 304.
		handled, w := run("GET", map[string]string{"If-Modified-Since": modHTTP}, Preconditions{ETag: strongTag, LastModified: mod})
		if !handled || w.Code != http.StatusNotModified {
			t.Fatalf("expected 304, got %v %d", handled, w.Code)
		}
		if w.Header().Get("ETag") != strongTag || w.Header().Get("Last-Modified") != modHTTP {
			t.Fatalf("304 missing headers: %v", w.Header())
		}
		// Older -> modified -> 200 (not handled).
		handled, _ = run("GET", map[string]string{"If-Modified-Since": olderHTTP}, Preconditions{LastModified: mod})
		if handled {
			t.Fatal("expected not handled when modified since")
		}
		// Non-GET/HEAD ignores If-Modified-Since.
		handled, _ = run("POST", map[string]string{"If-Modified-Since": newerHTTP}, Preconditions{LastModified: mod})
		if handled {
			t.Fatal("POST must ignore If-Modified-Since")
		}
	})

	t.Run("If-Match evaluated before If-None-Match", func(t *testing.T) {
		// If-Match fails -> 412 even if If-None-Match would have returned 304 on GET.
		handled, w := run("GET", map[string]string{
			"If-Match":      `"wrong"`,
			"If-None-Match": strongTag,
		}, Preconditions{ETag: strongTag})
		if !handled || w.Code != http.StatusPreconditionFailed {
			t.Fatalf("expected 412 before 304, got %v %d", handled, w.Code)
		}
	})
}

func TestCacheControlAndAddVary(t *testing.T) {
	if got := CacheControl(CacheOptions{}); got != "" {
		t.Fatalf("empty CacheOptions = %q", got)
	}
	got := CacheControl(CacheOptions{
		Public:               true,
		MaxAge:               5 * time.Minute,
		SharedMaxAge:         time.Hour,
		MustRevalidate:       true,
		Immutable:            true,
		StaleWhileRevalidate: 30 * time.Second,
	})
	want := "public, max-age=300, s-maxage=3600, must-revalidate, immutable, stale-while-revalidate=30"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}

	// Private wins over Public; negative durations ignored.
	got = CacheControl(CacheOptions{
		Public:  true,
		Private: true,
		NoCache: true,
		NoStore: true,
		MaxAge:  -time.Second,
	})
	if got != "private, no-cache, no-store" {
		t.Fatalf("got %q", got)
	}

	w := httptest.NewRecorder()
	SetCacheControl(w, CacheOptions{NoStore: true})
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("SetCacheControl failed: %q", w.Header().Get("Cache-Control"))
	}

	w = httptest.NewRecorder()
	w.Header().Add("Vary", "origin, Accept-Language")
	AddVary(w, "Origin", "accept-encoding", "ACCEPT-ENCODING", "X-Custom", "bad\r\nheader")
	if got := w.Header().Get("Vary"); got != "origin, Accept-Language, Accept-Encoding, X-Custom" {
		t.Fatalf("AddVary got %q", got)
	}
}

func TestConditionalMiddleware(t *testing.T) {
	body := []byte("conditional middleware response body")
	expectedETag := ETag(body)

	h := Conditional(1024)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write(body)
		case "/preset-etag":
			w.Header().Set("ETag", `"custom"`)
			_, _ = w.Write(body)
		case "/no-store":
			w.Header().Set("Cache-Control", "private, no-store")
			_, _ = w.Write(body)
		case "/large":
			_, _ = w.Write(bytes.Repeat([]byte("a"), 2048))
		case "/created":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write(body)
		case "/flush":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("chunk1"))
			_ = http.NewResponseController(w).Flush()
			_, _ = w.Write([]byte("chunk2"))
		case "/head-len":
			w.Header().Set("Content-Length", "999")
			w.WriteHeader(http.StatusOK)
		}
	}))

	// GET computes strong ETag.
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/ok", nil))
	if w.Code != 200 || w.Header().Get("ETag") != expectedETag || w.Body.String() != string(body) || w.Header().Get("Content-Length") != strconv.Itoa(len(body)) {
		t.Fatalf("GET /ok: code=%d etag=%q cl=%q body=%q", w.Code, w.Header().Get("ETag"), w.Header().Get("Content-Length"), w.Body.String())
	}

	// GET with matching If-None-Match returns 304 with empty body.
	r := httptest.NewRequest("GET", "/ok", nil)
	r.Header.Set("If-None-Match", expectedETag)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusNotModified || w.Body.Len() != 0 || w.Header().Get("ETag") != expectedETag {
		t.Fatalf("GET 304: code=%d len=%d etag=%q", w.Code, w.Body.Len(), w.Header().Get("ETag"))
	}

	// HEAD computes ETag, omits body on 200, and returns 304 on match.
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("HEAD", "/ok", nil))
	if w.Code != 200 || w.Body.Len() != 0 || w.Header().Get("ETag") != expectedETag {
		t.Fatalf("HEAD /ok: code=%d len=%d etag=%q", w.Code, w.Body.Len(), w.Header().Get("ETag"))
	}
	r = httptest.NewRequest("HEAD", "/ok", nil)
	r.Header.Set("If-None-Match", "W/"+expectedETag)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusNotModified || w.Body.Len() != 0 {
		t.Fatalf("HEAD 304: code=%d len=%d", w.Code, w.Body.Len())
	}

	// Bodyless HEAD with explicit Content-Length must not fabricate ETag(nil).
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("HEAD", "/head-len", nil))
	if w.Code != 200 || w.Header().Get("ETag") != "" || w.Header().Get("Content-Length") != "999" {
		t.Fatalf("HEAD /head-len: code=%d hdr=%v", w.Code, w.Header())
	}

	// Preset ETag is preserved.
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/preset-etag", nil))
	if w.Code != 200 || w.Header().Get("ETag") != `"custom"` {
		t.Fatalf("preset etag overwritten: %v", w.Header())
	}

	// Cache-Control: no-store skips ETag generation.
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/no-store", nil))
	if w.Code != 200 || w.Header().Get("ETag") != "" {
		t.Fatalf("no-store should not set ETag: %v", w.Header())
	}

	// Exceeding maxBytes streams through without ETag.
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/large", nil))
	if w.Code != 200 || w.Header().Get("ETag") != "" || w.Body.Len() != 2048 {
		t.Fatalf("large response: code=%d etag=%q len=%d", w.Code, w.Header().Get("ETag"), w.Body.Len())
	}

	// Non-200 streams through without ETag.
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/created", nil))
	if w.Code != http.StatusCreated || w.Header().Get("ETag") != "" {
		t.Fatalf("non-200: code=%d etag=%q", w.Code, w.Header().Get("ETag"))
	}

	// Non-GET/HEAD passes straight through.
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/ok", nil))
	if w.Code != 200 || w.Header().Get("ETag") != "" {
		t.Fatalf("POST should not set ETag: %v", w.Header())
	}

	// Flush commits immediately without ETag.
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/flush", nil))
	if w.Code != 200 || w.Header().Get("ETag") != "" || w.Body.String() != "chunk1chunk2" {
		t.Fatalf("flush: code=%d etag=%q body=%q", w.Code, w.Header().Get("ETag"), w.Body.String())
	}
}

func TestConditionalConcurrent(t *testing.T) {
	h := Conditional(0)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "payload-"+r.URL.Query().Get("i"))
	}))
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			payload := "payload-" + strconv.Itoa(i)
			etag := ETag([]byte(payload))
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest("GET", "/?i="+strconv.Itoa(i), nil))
			if w.Code != 200 || w.Header().Get("ETag") != etag {
				t.Errorf("i=%d: code=%d etag=%q want %q", i, w.Code, w.Header().Get("ETag"), etag)
			}
			req := httptest.NewRequest("GET", "/?i="+strconv.Itoa(i), nil)
			req.Header.Set("If-None-Match", etag)
			w = httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != http.StatusNotModified {
				t.Errorf("i=%d: expected 304 got %d", i, w.Code)
			}
		}(i)
	}
	wg.Wait()
}

func FuzzMatchETag(f *testing.F) {
	seeds := [][2]string{
		{`"abc"`, `"abc"`},
		{`W/"abc"`, `"abc"`},
		{`"a", "b", W/"c"`, `W/"c"`},
		{`*`, `"abc"`},
		{`"a,b"`, `"a,b"`},
		{`w/"abc"`, `"abc"`},
		{`"unclosed`, `"abc"`},
		{"\"a\r\nb\"", `"a"`},
		{`"", "x"`, `""`},
		{`,,,`, `"x"`},
	}
	for _, s := range seeds {
		f.Add(s[0], s[1], true)
		f.Add(s[0], s[1], false)
	}
	f.Fuzz(func(t *testing.T, header, etag string, strong bool) {
		got := MatchETag(header, etag, strong)
		// Strong match must always imply weak match.
		if strong && got && !MatchETag(header, etag, false) {
			t.Fatalf("strong match without weak match for header=%q etag=%q", header, etag)
		}
		// Control characters in target ETag must never match.
		if strings.ContainsAny(etag, "\r\n\x00") && got {
			t.Fatalf("matched target ETag with control characters: %q", etag)
		}
	})
}

func TestJoinedHeaderRepeatedFields(t *testing.T) {
	for _, tc := range []struct {
		values []string
		want   string
	}{
		{nil, ""},
		{[]string{" ", "\t"}, ""},
		{[]string{"", " * ", "\t"}, " * "},
		{[]string{`"a"`, " ", `"b"`, `"c"`}, `"a", "b", "c"`},
	} {
		h := http.Header{"If-Match": tc.values}
		got, ok := joinedHeader(h, "If-Match")
		if got != tc.want || ok != (tc.want != "") {
			t.Errorf("%q: got %q, %t; want %q", tc.values, got, ok, tc.want)
		}
	}
}

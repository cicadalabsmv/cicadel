package compress

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alexedwards/scs/v2/memstore"
	"github.com/cicadalabsmv/cicadel/pkg/security"
)

func gunzip(t *testing.T, data []byte) string {
	t.Helper()
	r, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	defer r.Close()
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("gunzip ReadAll: %v", err)
	}
	return string(out)
}

func TestGzipConfigValidation(t *testing.T) {
	if _, err := Gzip(Config{}); err != nil {
		t.Fatalf("default config rejected: %v", err)
	}
	for _, level := range []int{gzip.HuffmanOnly, gzip.DefaultCompression, gzip.BestSpeed, gzip.BestCompression} {
		if _, err := Gzip(Config{Level: level}); err != nil {
			t.Fatalf("valid level %d rejected: %v", level, err)
		}
	}
	for _, bad := range []Config{
		{Level: -3},
		{Level: 10},
		{MinBytes: -1},
		{ContentTypes: []string{"text"}},
		{ContentTypes: []string{"text/html; charset=utf-8"}},
		{ContentTypes: []string{"text/\r\n"}},
		{ContentTypes: []string{"*/html"}},
	} {
		if _, err := Gzip(bad); err == nil {
			t.Fatalf("invalid config accepted: %+v", bad)
		}
	}
}

func TestGzipBasicAndETagWeakening(t *testing.T) {
	mw, err := Gzip(Config{MinBytes: 64})
	if err != nil {
		t.Fatal(err)
	}
	payload := strings.Repeat("hello cicadel compression ", 20)
	h := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("ETag", `"strong123"`)
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		_, _ = io.WriteString(w, payload)
	}))

	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Accept-Encoding", "br, gzip;q=0.8")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("code=%d", w.Code)
	}
	if w.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected gzip, got %q", w.Header().Get("Content-Encoding"))
	}
	if w.Header().Get("ETag") != `W/"strong123"` {
		t.Fatalf("strong ETag not weakened: %q", w.Header().Get("ETag"))
	}
	if w.Header().Get("Content-Length") != "" {
		t.Fatalf("Content-Length not removed: %q", w.Header().Get("Content-Length"))
	}
	if !strings.Contains(w.Header().Get("Vary"), "Accept-Encoding") {
		t.Fatalf("missing Vary: %q", w.Header().Get("Vary"))
	}
	if got := gunzip(t, w.Body.Bytes()); got != payload {
		t.Fatalf("decompressed mismatch: len=%d want %d", len(got), len(payload))
	}

	// Already weak ETag stays weak without double W/.
	hWeak := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("ETag", `W/"alreadyweak"`)
		_, _ = io.WriteString(w, payload)
	}))
	w = httptest.NewRecorder()
	hWeak.ServeHTTP(w, req)
	if w.Header().Get("ETag") != `W/"alreadyweak"` {
		t.Fatalf("weak ETag mutated: %q", w.Header().Get("ETag"))
	}
}

func TestGzipAcceptEncodingNegotiation(t *testing.T) {
	if acceptsGzip([]string{"br, GZip;q=1, *", "X-GZip;q=0"}) {
		t.Fatal("explicit rejection in a second header must take precedence")
	}
	cases := []struct {
		header string
		want   bool
	}{
		{"", false},
		{"gzip", true},
		{"GZIP", true},
		{"x-gzip", true},
		{"deflate, gzip", true},
		{"gzip;q=1.000", true},
		{"gzip;q=0.5", true},
		{"gzip;q=0", false},
		{"gzip;q=0.0", false},
		{"gzip;q=0.000", false},
		{"*, gzip;q=0", false},
		{"gzip;q=0, *", false},
		{"*", true},
		{"*;q=0.1", true},
		{"*;q=0", false},
		{"br, deflate", false},
		{"gzip;q=1.5", false},
		{"gzip;q=-1", false},
		{"gzip;q=abc", false},
		{"gzip;q=0.0001", false},
	}
	for _, tc := range cases {
		var vals []string
		if tc.header != "" {
			vals = []string{tc.header}
		}
		if got := acceptsGzip(vals); got != tc.want {
			t.Errorf("acceptsGzip(%q) = %v, want %v", tc.header, got, tc.want)
		}
	}
}

func TestGzipBREACHDefaultsAndSkipConditions(t *testing.T) {
	payload := strings.Repeat("sensitive secret data ", 100)

	mwDefault, err := Gzip(Config{MinBytes: 64})
	if err != nil {
		t.Fatal(err)
	}
	mwOptIn, err := Gzip(Config{MinBytes: 64, CompressWithCookies: true, CompressAuthenticated: true})
	if err != nil {
		t.Fatal(err)
	}

	gzipReq := func(method, target string) *http.Request {
		r := httptest.NewRequest(method, target, nil)
		r.Header.Set("Accept-Encoding", "gzip")
		return r
	}

	t.Run("skips when response sets Set-Cookie by default", func(t *testing.T) {
		h := mwDefault(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: "secret"})
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, payload)
		}))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, gzipReq("GET", "/"))
		if w.Header().Get("Content-Encoding") != "" || w.Body.String() != payload {
			t.Fatalf("compressed Set-Cookie response by default: ce=%q", w.Header().Get("Content-Encoding"))
		}
		if w.Header().Get("Vary") != "Accept-Encoding" {
			t.Fatalf("missing Vary: %q", w.Header().Get("Vary"))
		}

		// Opt-in compresses.
		hOpt := mwOptIn(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: "secret"})
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, payload)
		}))
		w = httptest.NewRecorder()
		hOpt.ServeHTTP(w, gzipReq("GET", "/"))
		if w.Header().Get("Content-Encoding") != "gzip" || gunzip(t, w.Body.Bytes()) != payload {
			t.Fatalf("opt-in CompressWithCookies failed: ce=%q", w.Header().Get("Content-Encoding"))
		}
	})

	t.Run("skips when request has Cookie by default", func(t *testing.T) {
		h := mwDefault(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, payload)
		}))
		req := gzipReq("GET", "/")
		req.Header.Set("Cookie", "cicadel_session=abc")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Header().Get("Content-Encoding") != "" {
			t.Fatalf("compressed request carrying Cookie by default")
		}
	})

	t.Run("skips when request has Authorization by default", func(t *testing.T) {
		h := mwDefault(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, payload)
		}))
		req := gzipReq("GET", "/")
		req.Header.Set("Authorization", "Bearer tok")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Header().Get("Content-Encoding") != "" || w.Body.String() != payload {
			t.Fatalf("compressed Authorization request by default")
		}

		// Opt-in compresses.
		hOpt := mwOptIn(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, payload)
		}))
		w = httptest.NewRecorder()
		hOpt.ServeHTTP(w, req)
		if w.Header().Get("Content-Encoding") != "gzip" || gunzip(t, w.Body.Bytes()) != payload {
			t.Fatalf("opt-in CompressAuthenticated failed")
		}
	})

	t.Run("skips small bodies, uncompressible MIME, no-transform, existing encoding, HEAD, 204/304, q=0", func(t *testing.T) {
		// Small body (< MinBytes)
		hSmall := mwDefault(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			w.Header().Set("ETag", `"keepstrong"`)
			_, _ = io.WriteString(w, "tiny")
		}))
		w := httptest.NewRecorder()
		hSmall.ServeHTTP(w, gzipReq("GET", "/"))
		if w.Header().Get("Content-Encoding") != "" || w.Body.String() != "tiny" || w.Header().Get("ETag") != `"keepstrong"` {
			t.Fatalf("small body compressed or ETag weakened: hdr=%v body=%q", w.Header(), w.Body.String())
		}

		// Uncompressible MIME (image/png)
		hPNG := mwDefault(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "image/png")
			_, _ = io.WriteString(w, payload)
		}))
		w = httptest.NewRecorder()
		hPNG.ServeHTTP(w, gzipReq("GET", "/"))
		if w.Header().Get("Content-Encoding") != "" {
			t.Fatalf("image/png should not be compressed")
		}

		// Cache-Control: no-transform
		hNT := mwDefault(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			w.Header().Set("Cache-Control", "public, no-transform, max-age=60")
			_, _ = io.WriteString(w, payload)
		}))
		w = httptest.NewRecorder()
		hNT.ServeHTTP(w, gzipReq("GET", "/"))
		if w.Header().Get("Content-Encoding") != "" {
			t.Fatalf("no-transform should not be compressed")
		}

		// Pre-existing Content-Encoding
		hPre := mwDefault(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			w.Header().Set("Content-Encoding", "br")
			_, _ = io.WriteString(w, payload)
		}))
		w = httptest.NewRecorder()
		hPre.ServeHTTP(w, gzipReq("GET", "/"))
		if w.Header().Get("Content-Encoding") != "br" || w.Body.String() != payload {
			t.Fatalf("existing Content-Encoding overwritten: %q", w.Header().Get("Content-Encoding"))
		}

		// HEAD
		hHead := mwDefault(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(http.StatusOK)
		}))
		w = httptest.NewRecorder()
		hHead.ServeHTTP(w, gzipReq("HEAD", "/"))
		if w.Header().Get("Content-Encoding") != "" || w.Body.Len() != 0 {
			t.Fatalf("HEAD should not compress")
		}

		// 204 and 304
		for _, code := range []int{http.StatusNoContent, http.StatusNotModified} {
			hStatus := mwDefault(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(code)
			}))
			w = httptest.NewRecorder()
			hStatus.ServeHTTP(w, gzipReq("GET", "/"))
			if w.Code != code || w.Header().Get("Content-Encoding") != "" || w.Body.Len() != 0 {
				t.Fatalf("status %d compressed: ce=%q len=%d", code, w.Header().Get("Content-Encoding"), w.Body.Len())
			}
		}

		// Accept-Encoding: gzip;q=0
		hText := mwDefault(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			_, _ = io.WriteString(w, payload)
		}))
		req := httptest.NewRequest("GET", "/", nil)
		req.Header.Set("Accept-Encoding", "gzip;q=0")
		w = httptest.NewRecorder()
		hText.ServeHTTP(w, req)
		if w.Header().Get("Content-Encoding") != "" || w.Body.String() != payload {
			t.Fatalf("gzip;q=0 was compressed")
		}
		if w.Header().Get("Vary") != "Accept-Encoding" {
			t.Fatalf("Vary not set on q=0: %q", w.Header().Get("Vary"))
		}
	})
}

func TestGzipFlushAndResponseController(t *testing.T) {
	mw, err := Gzip(Config{MinBytes: 16})
	if err != nil {
		t.Fatal(err)
	}

	// Flush after MinBytes flushes compressed stream through ResponseController.
	h := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, strings.Repeat("a", 32))
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Errorf("Flush failed: %v", err)
		}
		_, _ = io.WriteString(w, "tail")
	}))
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if !w.Flushed || w.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected flushed gzip response, flushed=%v ce=%q", w.Flushed, w.Header().Get("Content-Encoding"))
	}
	if got := gunzip(t, w.Body.Bytes()); got != strings.Repeat("a", 32)+"tail" {
		t.Fatalf("flushed gzip body mismatch: %q", got)
	}

	// Early Flush before MinBytes commits uncompressed without stalling.
	hEarly := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "hi")
		_ = http.NewResponseController(w).Flush()
		_, _ = io.WriteString(w, strings.Repeat("b", 64))
	}))
	w = httptest.NewRecorder()
	hEarly.ServeHTTP(w, req)
	if !w.Flushed || w.Header().Get("Content-Encoding") != "" || w.Body.String() != "hi"+strings.Repeat("b", 64) {
		t.Fatalf("early flush: flushed=%v ce=%q body=%q", w.Flushed, w.Header().Get("Content-Encoding"), w.Body.String())
	}
}

func TestGzipConcurrentRace(t *testing.T) {
	mw, err := Gzip(Config{MinBytes: 32})
	if err != nil {
		t.Fatal(err)
	}
	h := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, strings.Repeat("worker-"+r.URL.Query().Get("id")+"-", 16))
	}))

	var wg sync.WaitGroup
	for i := range 40 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			req := httptest.NewRequest("GET", "/?id="+strconv.Itoa(i), nil)
			req.Header.Set("Accept-Encoding", "gzip")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			want := strings.Repeat("worker-"+strconv.Itoa(i)+"-", 16)
			if w.Header().Get("Content-Encoding") != "gzip" {
				t.Errorf("worker %d not compressed", i)
				return
			}
			if got := gunzip(t, w.Body.Bytes()); got != want {
				t.Errorf("worker %d mismatch: got %q want %q", i, got, want)
			}
		}(i)
	}
	wg.Wait()
}

type passthroughRW struct {
	http.ResponseWriter
}

func (p *passthroughRW) Unwrap() http.ResponseWriter { return p.ResponseWriter }

func TestGzipBREACHInitialSessionCreation(t *testing.T) {
	sessions := security.NewSessions(memstore.NewWithCleanupInterval(0), false)
	gzipMW, err := Gzip(Config{})
	if err != nil {
		t.Fatal(err)
	}
	largeHTML := "<!doctype html><html><body>" + strings.Repeat("<p>cicadel breach regression test payload</p>", 80) + "</body></html>"

	t.Run("cookie-less request creating session via CSRFToken is not gzipped", func(t *testing.T) {
		var tok string
		h := sessions.LoadAndSave(gzipMW(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			tok = sessions.CSRFToken(r.Context())
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, largeHTML+"<input name=\"csrf_token\" value=\""+tok+"\">")
		})))
		req := httptest.NewRequest(http.MethodGet, "/login", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)

		if w.Code != http.StatusOK {
			t.Fatalf("status = %d", w.Code)
		}
		if len(w.Header().Values("Set-Cookie")) == 0 {
			t.Fatal("expected Set-Cookie on initial session creation")
		}
		if ce := w.Header().Get("Content-Encoding"); ce != "" {
			t.Fatalf("BREACH bypass: compressed response with pending Set-Cookie (Content-Encoding=%q)", ce)
		}
		if !strings.Contains(w.Body.String(), tok) {
			t.Fatal("response body did not contain uncompressed CSRF token")
		}
	})

	t.Run("session mutation after initial buffered write still disables gzip", func(t *testing.T) {
		var tok string
		h := sessions.LoadAndSave(gzipMW(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			// Write fewer than MinBytes (1024) before touching the session.
			_, _ = io.WriteString(w, "<!doctype html><html><head><title>Login</title></head><body>")
			tok = sessions.CSRFToken(r.Context())
			_, _ = io.WriteString(w, "<input name=\"csrf_token\" value=\""+tok+"\">"+largeHTML)
		})))
		req := httptest.NewRequest(http.MethodGet, "/login", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)

		if len(w.Header().Values("Set-Cookie")) == 0 {
			t.Fatal("expected Set-Cookie")
		}
		if ce := w.Header().Get("Content-Encoding"); ce != "" {
			t.Fatalf("BREACH bypass on late session mutation: Content-Encoding=%q", ce)
		}
		if !strings.Contains(w.Body.String(), tok) {
			t.Fatal("response body missing uncompressed CSRF token")
		}
	})

	t.Run("unwraps intermediate ResponseWriter wrappers between LoadAndSave and Gzip", func(t *testing.T) {
		wrapMW := func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				next.ServeHTTP(&passthroughRW{ResponseWriter: w}, r)
			})
		}
		h := sessions.LoadAndSave(wrapMW(gzipMW(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = sessions.CSRFToken(r.Context())
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, largeHTML)
		}))))
		req := httptest.NewRequest(http.MethodGet, "/login", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)

		if len(w.Header().Values("Set-Cookie")) == 0 {
			t.Fatal("expected Set-Cookie")
		}
		if ce := w.Header().Get("Content-Encoding"); ce != "" {
			t.Fatalf("BREACH bypass through wrapper middleware: Content-Encoding=%q", ce)
		}
	})

	t.Run("cookie-less unmodified request still gets gzipped", func(t *testing.T) {
		h := sessions.LoadAndSave(gzipMW(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, largeHTML)
		})))
		req := httptest.NewRequest(http.MethodGet, "/public", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)

		if len(w.Header().Values("Set-Cookie")) != 0 {
			t.Fatalf("unexpected Set-Cookie on unmodified request: %v", w.Header().Values("Set-Cookie"))
		}
		if ce := w.Header().Get("Content-Encoding"); ce != "gzip" {
			t.Fatalf("expected gzip for unmodified cookie-less request, got %q", ce)
		}
		if got := gunzip(t, w.Body.Bytes()); got != largeHTML {
			t.Fatalf("decompressed payload mismatch: got len %d want %d", len(got), len(largeHTML))
		}
	})
}

func FuzzAcceptEncoding(f *testing.F) {
	for _, s := range []string{
		"", "gzip", "gzip;q=0", "gzip;q=0.5", "*, gzip;q=0", "br, deflate, gzip;q=1.0",
		"x-gzip;q=0.001", "*;q=0", "gzip;q=0.000", "gzip;foo=bar;q=0.5", ";;;,,,", "gzip;q=NaN",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, hdr string) {
		_ = acceptsGzip([]string{hdr})
		// Explicitly appending gzip;q=0 must always reject gzip.
		if acceptsGzip([]string{hdr, "gzip;q=0"}) {
			t.Fatalf("accepted gzip despite explicit gzip;q=0 alongside %q", hdr)
		}
	})
}

func TestGzipLevels(t *testing.T) {
	_, body := benchmarkBody("JSON", 8<<10)
	for level := gzip.HuffmanOnly; level <= gzip.BestCompression; level++ {
		t.Run(strconv.Itoa(level), func(t *testing.T) {
			mw, err := Gzip(Config{Level: level})
			if err != nil {
				t.Fatal(err)
			}
			wantLevel := level
			if level == 0 {
				wantLevel = gzip.BestSpeed
			}
			var want bytes.Buffer
			gz, err := gzip.NewWriterLevel(&want, wantLevel)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := gz.Write(body); err != nil {
				t.Fatal(err)
			}
			if err := gz.Close(); err != nil {
				t.Fatal(err)
			}

			h := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(body)
			}))
			req := httptest.NewRequest("GET", "/", nil)
			req.Header.Set("Accept-Encoding", "gzip")
			for range 2 {
				w := httptest.NewRecorder()
				h.ServeHTTP(w, req)
				if !bytes.Equal(w.Body.Bytes(), want.Bytes()) {
					t.Fatalf("output differs from stdlib gzip level %d", wantLevel)
				}
			}
		})
	}
}

func TestWriterPoolBurst(t *testing.T) {
	p := newWriterPool(gzip.BestSpeed)
	limit := min(2*runtime.GOMAXPROCS(0), 32)
	if cap(p.idle) != limit {
		t.Fatalf("pool capacity = %d, want %d", cap(p.idle), limit)
	}
	writers := make([]*pooledGzipWriter, 500)
	for i := range writers {
		writers[i] = p.get(io.Discard)
	}
	for _, w := range writers {
		p.put(w)
		if w.dst.Writer != nil {
			t.Fatal("released writer retained destination")
		}
	}
	if len(p.idle) != limit {
		t.Fatalf("retained %d writers after burst, want %d", len(p.idle), limit)
	}
}

func TestGzipStreamingAcrossBlocks(t *testing.T) {
	mw, err := Gzip(Config{})
	if err != nil {
		t.Fatal(err)
	}
	_, body := benchmarkBody("HTML", 256<<10)
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	out := httptest.NewRecorder()
	h := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		for _, chunk := range [][]byte{body[:10], body[10 : 192<<10], body[192<<10:]} {
			if n, err := w.Write(chunk); n != len(chunk) || err != nil {
				t.Fatalf("Write = %d, %v, want %d, nil", n, err, len(chunk))
			}
		}
		if out.Body.Len() <= 10 {
			t.Fatal("expected compressed blocks before the handler returned")
		}
	}))
	h.ServeHTTP(out, req)
	if got := gunzip(t, out.Body.Bytes()); got != string(body) {
		t.Fatal("streamed blocks and final output did not reconstruct the response")
	}
}

type slowResponse struct {
	*httptest.ResponseRecorder
	blocked chan<- struct{}
	resume  <-chan struct{}
}

func (w *slowResponse) Write(p []byte) (int, error) {
	if w.Body.Len() == 10 { // gzip header sent, final payload still pending
		w.blocked <- struct{}{}
		<-w.resume
	}
	return w.ResponseRecorder.Write(p)
}

func TestGzipSlowReaders(t *testing.T) {
	mw, err := Gzip(Config{})
	if err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	var pool *writerPool
	h := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { pool = w.(*gzipResponseWriter).pool })
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, strings.Repeat(r.URL.Path, 512))
	}))

	const clients = 500
	blocked := make(chan struct{}, clients)
	resume := make(chan struct{})
	var wg sync.WaitGroup
	for i := range clients {
		wg.Go(func() {
			path := "/" + strconv.Itoa(i)
			req := httptest.NewRequest("GET", path, nil)
			req.Header.Set("Accept-Encoding", "gzip")
			w := &slowResponse{httptest.NewRecorder(), blocked, resume}
			h.ServeHTTP(w, req)
			if got := gunzip(t, w.Body.Bytes()); got != strings.Repeat(path, 512) {
				t.Errorf("corrupt response for %s", path)
			}
		})
	}
	defer wg.Wait()
	defer close(resume)
	timeout := time.After(10 * time.Second)
	for range clients {
		select {
		case <-blocked:
		case <-timeout:
			t.Fatal("timed out waiting for blocked clients")
		}
	}
	if len(pool.idle) == 0 {
		t.Fatal("no writers available during blocked final sends")
	}
}

type failedResponse struct{ *httptest.ResponseRecorder }

func (failedResponse) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestGzipWriteErrorReset(t *testing.T) {
	mw, err := Gzip(Config{MinBytes: 1})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	var writeErr error
	h := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, writeErr = io.WriteString(w, "body")
	}))
	h.ServeHTTP(failedResponse{httptest.NewRecorder()}, req)
	if writeErr != io.ErrClosedPipe {
		t.Fatalf("Write error = %v, want closed pipe", writeErr)
	}
	out := httptest.NewRecorder()
	h.ServeHTTP(out, req)
	if writeErr != nil || gunzip(t, out.Body.Bytes()) != "body" {
		t.Fatalf("failed to reuse writer after error: %v", writeErr)
	}
}

type panicResponse struct{ *httptest.ResponseRecorder }

func (w panicResponse) Write(p []byte) (int, error) {
	if w.Body.Len() > 0 {
		panic("send")
	}
	return w.ResponseRecorder.Write(p)
}

func TestGzipPanicCleanup(t *testing.T) {
	for _, stage := range []string{"handler", "flush", "finish"} {
		t.Run(stage, func(t *testing.T) {
			mw, err := Gzip(Config{MinBytes: 1})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest("GET", "/", nil)
			req.Header.Set("Accept-Encoding", "gzip")
			var pool *writerPool
			var first *pooledGzipWriter
			h := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, "partial secret")
				g := w.(*gzipResponseWriter)
				pool, first = g.pool, g.gz
				switch stage {
				case "handler":
					panic("handler")
				case "flush":
					g.Flush()
				}
			}))
			w := panicResponse{httptest.NewRecorder()}
			func() {
				defer func() {
					want := "send"
					if stage == "handler" {
						want = "handler"
					}
					if got := recover(); got != want {
						t.Fatalf("panic = %v, want %s", got, want)
					}
				}()
				h.ServeHTTP(w, req)
			}()
			if len(pool.idle) != 1 || first.dst.Writer != nil {
				t.Fatal("panic did not return exactly one detached writer")
			}
			if w.Body.Len() != 10 {
				t.Fatal("unexpected output during panic cleanup")
			}
			next := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, "next response")
				if w.(*gzipResponseWriter).gz != first {
					t.Fatal("writer was not reused")
				}
			}))
			out := httptest.NewRecorder()
			next.ServeHTTP(out, req)
			if got := gunzip(t, out.Body.Bytes()); got != "next response" {
				t.Fatalf("unexpected data after panic: %q", got)
			}
		})
	}
}

func TestGzipSplitThreshold(t *testing.T) {
	mw, err := Gzip(Config{MinBytes: 16})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		body     string
		cookie   bool
		encoding string
	}{
		{"<!doctype html>", false, ""},
		{"<!doctype html>!", false, "gzip"},
		{"<!doctype html>!", true, ""},
		{"\x89PNG\r\n\x1a\n12345678", false, ""},
	} {
		h := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, tc.body[:3])
			if tc.cookie {
				w.Header().Set("Set-Cookie", "sid=secret")
			}
			_, _ = io.WriteString(w, tc.body[3:])
		}))
		req := httptest.NewRequest("GET", "/", nil)
		req.Header.Set("Accept-Encoding", "GZip")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Header().Get("Vary") != "Accept-Encoding" || w.Header().Get("Content-Encoding") != tc.encoding ||
			w.Header().Get("Content-Type") != http.DetectContentType([]byte(tc.body)) {
			t.Fatalf("unexpected headers for %+v: %v", tc, w.Header())
		}
		got := w.Body.String()
		if tc.encoding == "gzip" {
			got = gunzip(t, w.Body.Bytes())
		}
		if got != tc.body {
			t.Fatalf("got %q, want %q", got, tc.body)
		}
	}
}

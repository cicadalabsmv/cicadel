package apptest

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"sort"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/observability"
)

// Client sends requests through the real handler stack without sockets. Each
// client owns its cookie jar; create one per user. Redirects are never followed.
// CSRF, authentication, host validation, and other middleware remain active.
// Use httptest.NewServer when testing transport behavior or streaming.
type Client struct {
	handler    http.Handler
	jar        http.CookieJar
	queryStats *observability.QueryStats
}

func NewClient(handler http.Handler) *Client {
	jar, _ := cookiejar.New(nil)
	return &Client{handler: handler, jar: jar}
}

// Do accepts an ordinary request. Relative URLs resolve against the test origin.
// An explicit Host is preserved for host-validation tests. Requests to other
// origins are rejected; this client never contacts the network.
func (c *Client) Do(req *http.Request) (*http.Response, error) {
	if req == nil || req.URL == nil {
		return nil, fmt.Errorf("apptest: request and URL required")
	}
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	origin, _ := url.Parse("https://testserver")
	target := origin.ResolveReference(req.URL)
	if target.Scheme != origin.Scheme || target.Host != origin.Host || target.User != nil {
		return nil, fmt.Errorf("apptest: request must use https://testserver")
	}
	r := req.Clone(req.Context())
	r.URL = target
	if r.Header == nil {
		r.Header = make(http.Header)
	}
	r.RequestURI = target.RequestURI()
	r.Proto, r.ProtoMajor, r.ProtoMinor = "HTTP/1.1", 1, 1
	if r.Host == "" {
		r.Host = target.Host
	}
	r.RemoteAddr = "192.0.2.1:1234"
	r.TLS = &tls.ConnectionState{HandshakeComplete: true}
	if r.Body == nil {
		r.Body = http.NoBody
	}
	defer r.Body.Close()
	for _, cookie := range c.jar.Cookies(target) {
		r.AddCookie(cookie)
	}
	recorder := httptest.NewRecorder()
	c.handler.ServeHTTP(recorder, r)
	res := recorder.Result()
	res.Request = r
	c.jar.SetCookies(target, res.Cookies())
	return res, nil
}

// Response buffers a response for repeated assertions. The response body has
// been closed; use Body or BodyString instead of HTTP.Body.
type Response struct {
	HTTP *http.Response
	Body []byte
}

// BodyString returns the buffered response body as a string.
func (r *Response) BodyString() string {
	if r == nil {
		return ""
	}
	return string(r.Body)
}

// Request makes a bounded, test-scoped request and closes its response body.
func (c *Client) Request(t testing.TB, method, path string, body io.Reader, headers http.Header) *Response {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, path, body)
	if err != nil {
		t.Fatalf("create test request: %v", err)
	}
	req.Header = make(http.Header, len(headers))
	for k, vals := range headers {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	res, err := c.Do(req)
	if err != nil {
		t.Fatalf("test request: %v", err)
	}
	defer res.Body.Close()
	const limit = 4 << 20
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		t.Fatalf("read test response: %v", err)
	}
	if len(data) > limit {
		t.Fatalf("test response exceeds %d bytes; use Client.Do for large responses", limit)
	}
	return &Response{HTTP: res, Body: data}
}

func (c *Client) Get(t testing.TB, path string) *Response {
	t.Helper()
	return c.Request(t, http.MethodGet, path, nil, nil)
}
func (c *Client) Post(t testing.TB, path string, body io.Reader, headers http.Header) *Response {
	t.Helper()
	return c.Request(t, http.MethodPost, path, body, headers)
}
func (c *Client) Put(t testing.TB, path string, body io.Reader, headers http.Header) *Response {
	t.Helper()
	return c.Request(t, http.MethodPut, path, body, headers)
}
func (c *Client) Patch(t testing.TB, path string, body io.Reader, headers http.Header) *Response {
	t.Helper()
	return c.Request(t, http.MethodPatch, path, body, headers)
}
func (c *Client) Delete(t testing.TB, path string, headers http.Header) *Response {
	t.Helper()
	return c.Request(t, http.MethodDelete, path, nil, headers)
}
func (c *Client) PostForm(t testing.TB, path string, values url.Values) *Response {
	t.Helper()
	return c.Request(t, http.MethodPost, path, strings.NewReader(values.Encode()), http.Header{"Content-Type": {"application/x-www-form-urlencoded"}})
}
func (c *Client) JSON(t testing.TB, method, path string, value any) *Response {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode test request JSON: %v", err)
	}
	return c.Request(t, method, path, bytes.NewReader(data), http.Header{"Content-Type": {"application/json"}})
}

// UploadFile describes one file part for PostMultipart and SubmitMultipart.
type UploadFile struct {
	Field       string
	Filename    string
	ContentType string
	Body        []byte
}

// PostMultipart sends a multipart/form-data POST request. Any csrf_token field
// is written before file parts so security.CSRF can peek it without consuming
// the upload body.
func (c *Client) PostMultipart(t testing.TB, path string, fields url.Values, files ...UploadFile) *Response {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if tokens := fields["csrf_token"]; len(tokens) > 0 {
		for _, v := range tokens {
			if err := mw.WriteField("csrf_token", v); err != nil {
				t.Fatalf("write multipart csrf_token: %v", err)
			}
		}
	}
	keys := make([]string, 0, len(fields))
	for k := range fields {
		if k != "csrf_token" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		for _, v := range fields[k] {
			if err := mw.WriteField(k, v); err != nil {
				t.Fatalf("write multipart field %q: %v", k, err)
			}
		}
	}
	for _, f := range files {
		ct := f.ContentType
		if ct == "" {
			ct = "application/octet-stream"
		}
		h := make(textproto.MIMEHeader)
		h.Set("Content-Disposition", fmt.Sprintf(`form-data; name=%q; filename=%q`, f.Field, f.Filename))
		h.Set("Content-Type", ct)
		part, err := mw.CreatePart(h)
		if err != nil {
			t.Fatalf("create multipart file %q: %v", f.Field, err)
		}
		if _, err := part.Write(f.Body); err != nil {
			t.Fatalf("write multipart file %q: %v", f.Field, err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("close multipart writer: %v", err)
	}
	return c.Request(t, http.MethodPost, path, &buf, http.Header{"Content-Type": {mw.FormDataContentType()}})
}

// SubmitMultipart loads page, extracts its CSRF token, places csrf_token before
// any file parts, and posts the multipart form to action.
func (c *Client) SubmitMultipart(t testing.TB, page, action string, fields url.Values, files ...UploadFile) *Response {
	t.Helper()
	token := c.CSRFToken(t, page)
	copyFields := make(url.Values, len(fields)+1)
	for k, v := range fields {
		copyFields[k] = append([]string(nil), v...)
	}
	copyFields.Set("csrf_token", token)
	return c.PostMultipart(t, action, copyFields, files...)
}

// Cookies returns the cookies currently held in the client's jar for https://testserver.
func (c *Client) Cookies() []*http.Cookie {
	origin, _ := url.Parse("https://testserver/")
	return c.jar.Cookies(origin)
}

// Cookie returns the named cookie from the client's jar for https://testserver.
func (c *Client) Cookie(name string) (*http.Cookie, bool) {
	for _, ck := range c.Cookies() {
		if ck.Name == name {
			return ck, true
		}
	}
	return nil, false
}

var _ interface {
	Do(*http.Request) (*http.Response, error)
} = (*Client)(nil)

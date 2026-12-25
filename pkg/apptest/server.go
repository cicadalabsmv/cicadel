package apptest

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/settings"
)

// LiveSettings returns environment-independent settings suitable for live
// loopback HTTP/HTTPS server tests (StartServer / StartTLSServer).
// AllowedHosts permits 127.0.0.1 and localhost, and SecureCookies is enabled.
func LiveSettings() settings.Settings {
	s := Settings()
	s.AllowedHosts = []string{"127.0.0.1", "localhost", "testserver"}
	return s
}

// Server runs an http.Handler on a real loopback socket with deterministic
// readiness and graceful cleanup. Use it when testing wire-level behavior such
// as streaming, HEAD body suppression, TLS, timeouts or real cookie jars.
type Server struct {
	URL    string
	Host   string
	TLS    bool
	Client *http.Client

	server    *httptest.Server
	closeOnce sync.Once
}

// StartServer binds 127.0.0.1:0, starts a live HTTP server serving handler,
// waits until the listener accepts connections, and registers graceful shutdown
// on t.Cleanup.
func StartServer(t testing.TB, handler http.Handler) *Server {
	t.Helper()
	return startServer(t, handler, false)
}

// StartTLSServer binds 127.0.0.1:0, starts a live HTTPS server with a test
// certificate trusted by Server.Client, waits until the listener accepts
// connections, and registers graceful shutdown on t.Cleanup.
func StartTLSServer(t testing.TB, handler http.Handler) *Server {
	t.Helper()
	return startServer(t, handler, true)
}

func startServer(t testing.TB, handler http.Handler, useTLS bool) *Server {
	t.Helper()
	if handler == nil {
		t.Fatal("apptest: live server requires a handler")
	}
	srv := httptest.NewUnstartedServer(handler)
	srv.Config.BaseContext = func(net.Listener) context.Context { return t.Context() }
	if useTLS {
		srv.StartTLS()
	} else {
		srv.Start()
	}

	baseClient := srv.Client()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{
		Transport: baseClient.Transport,
		Jar:       jar,
		Timeout:   15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	parsed, err := url.Parse(srv.URL)
	if err != nil {
		srv.Close()
		t.Fatalf("apptest: parse live server URL: %v", err)
	}

	s := &Server{
		URL:    srv.URL,
		Host:   parsed.Host,
		TLS:    useTLS,
		Client: client,
		server: srv,
	}
	t.Cleanup(s.Close)
	return s
}

// Close gracefully drains active connections and closes the live server.
func (s *Server) Close() {
	if s == nil {
		return
	}
	s.closeOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = s.server.Config.Shutdown(ctx)
		s.server.Close()
		s.Client.CloseIdleConnections()
	})
}

// Do sends req against the live server. Relative URLs resolve against s.URL.
func (s *Server) Do(req *http.Request) (*http.Response, error) {
	origin, err := url.Parse(s.URL)
	if err != nil {
		return nil, err
	}
	r := req.Clone(req.Context())
	if !r.URL.IsAbs() {
		r.URL = origin.ResolveReference(r.URL)
	}
	return s.Client.Do(r)
}

// Request makes a bounded live HTTP request and buffers up to 4 MiB of body.
func (s *Server) Request(t testing.TB, method, path string, body io.Reader, headers http.Header) *Response {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, path, body)
	if err != nil {
		t.Fatalf("create live test request: %v", err)
	}
	req.Header = make(http.Header, len(headers))
	for k, vals := range headers {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	res, err := s.Do(req)
	if err != nil {
		t.Fatalf("live test request %s %s: %v", method, path, err)
	}
	defer res.Body.Close()
	const limit = 4 << 20
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		t.Fatalf("read live test response: %v", err)
	}
	if len(data) > limit {
		t.Fatalf("live test response exceeds %d bytes; use Server.Do for large responses", limit)
	}
	return &Response{HTTP: res, Body: data}
}

// Get sends a live GET request to path.
func (s *Server) Get(t testing.TB, path string) *Response {
	t.Helper()
	return s.Request(t, http.MethodGet, path, nil, nil)
}

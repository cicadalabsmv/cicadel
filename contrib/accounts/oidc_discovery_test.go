package accounts

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestDiscoverySharesRequestAcrossCancellations(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			close(started)
		}
		<-release
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"issuer":"http://%s/issuer","authorization_endpoint":"https://login.example/auth","token_endpoint":"https://tokens.example/token"}`, r.Host)
	}))
	defer server.Close()
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	c := newOIDCClient(OIDCProvider{Issuer: server.URL + "/issuer"}, "")
	discover := func(ctx context.Context) <-chan error {
		ch := make(chan error, 1)
		go func() {
			config, verifier, err := c.discover(ctx)
			if err == nil && (config == nil || verifier == nil || c.authOrigin() != "https://login.example") {
				err = errors.New("incomplete discovery result")
			}
			ch <- err
		}()
		return ch
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	first := discover(ctx)
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("discovery never started")
	}
	var others []<-chan error
	for range 16 {
		others = append(others, discover(t.Context()))
	}
	cancel()
	select {
	case err := <-first:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("initiator: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("initiator blocked after cancellation")
	}
	waiter, stop := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer stop()
	if err := <-discover(waiter); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiter: %v", err)
	}
	if origin := c.authOrigin(); origin != server.URL {
		t.Fatalf("pending origin %q", origin)
	}
	unblock()
	for _, ch := range others {
		if err := <-ch; err != nil {
			t.Fatal(err)
		}
	}
	if err := <-discover(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("discovery requests = %d", got)
	}
}

func TestDiscoveryPublishesOnlyValidatedEndpoints(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth, token := "https://login.example/auth", "https://tokens.example/token"
		switch requests.Add(1) {
		case 1:
			auth = "http://insecure.example/auth"
		case 2:
			token = "https://tokens.example/token?query"
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"issuer":"http://%s","authorization_endpoint":%q,"token_endpoint":%q}`, r.Host, auth, token)
	}))
	defer server.Close()
	c := newOIDCClient(OIDCProvider{Issuer: server.URL}, "")
	for range 2 {
		if cfg, v, err := c.discover(t.Context()); err == nil || cfg != nil || v != nil || c.authOrigin() != server.URL {
			t.Fatalf("invalid discovery published: %v %v", c.authOrigin(), err)
		}
	}
	if _, _, err := c.discover(t.Context()); err != nil {
		t.Fatal(err)
	}
	origin := c.authOrigin()
	if origin != "https://login.example" {
		t.Fatalf("authorization origin %q", origin)
	}
	if !validAuthTarget("https://login.example/auth?state=test", origin) {
		t.Fatal("rejected matching origin")
	}
	if validAuthTarget("https://other.example/auth", origin) {
		t.Fatal("accepted mismatched origin")
	}
	if validAuthTarget("http://insecure.example/auth", "") {
		t.Fatal("accepted insecure legacy handoff")
	}
}

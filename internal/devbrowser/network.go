package devbrowser

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

// Fetch filters the page's requests. Enforce the same boundary again at
// socket creation, including workers, popups, redirects and DNS rebinding.
type policy struct {
	origin   string
	external bool
}

func validOrigin(raw string) bool {
	u, e := url.Parse(raw)
	return e == nil && u.User == nil && u.Host != "" && (u.Scheme == "http" || u.Scheme == "https") && raw == u.Scheme+"://"+u.Host && (net.ParseIP(u.Hostname()).IsLoopback() || u.Hostname() == "localhost")
}

func (p policy) target(path string) (string, error) {
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") || strings.ContainsAny(path, "\\\r\n\t") {
		return "", errors.New("expected an absolute local path")
	}
	raw := p.origin + path
	if !p.allow(raw, true) {
		return "", errors.New("blocked navigation")
	}
	return raw, nil
}

func (p policy) allow(raw string, document bool) bool {
	u, e := url.Parse(raw)
	if e != nil || u.User != nil || u.Hostname() == "" || u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	if u.Scheme+"://"+u.Host == p.origin {
		return true
	}
	if document || !p.external {
		return false
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || host == "metadata.google.internal" {
		return false
	}
	if ip, e := netip.ParseAddr(host); e == nil {
		return public(ip)
	}
	return true // Every DNS answer is checked at dial time.
}

func public(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Zone() != "" {
		return false
	}
	for _, s := range []string{"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4", "168.63.129.16/32", "2001::/23", "2001:db8::/32", "2002::/16"} {
		if netip.MustParsePrefix(s).Contains(ip) {
			return false
		}
	}
	return ip.Is4() || netip.MustParsePrefix("2000::/3").Contains(ip)
}

func (p policy) dial(ctx context.Context, scheme, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	u, _ := url.Parse(p.origin)
	local := scheme == u.Scheme && host == u.Hostname() && (port == u.Port() || u.Port() == "" && (scheme == "http" && port == "80" || scheme == "https" && port == "443"))
	denied := errors.New("blocked browser destination")
	if !local && !p.external {
		return nil, denied
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	for _, ip := range ips {
		if local && !ip.IsLoopback() || !local && !public(ip) {
			return nil, denied
		}
	}
	d := net.Dialer{Timeout: 5 * time.Second}
	for _, ip := range ips {
		var c net.Conn
		c, err = d.DialContext(ctx, "tcp", net.JoinHostPort(ip.String(), port))
		if err == nil {
			return c, nil
		}
	}
	return nil, errors.Join(denied, err)
}

func (p policy) proxy(ctx context.Context) (string, func(), error) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	tr := &http.Transport{DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) { return p.dial(ctx, "http", addr) }, DisableCompression: true}
	forward := httputil.ReverseProxy{Transport: tr, Rewrite: func(r *httputil.ProxyRequest) { r.Out.Host = r.In.URL.Host }}
	ctx, cancel := context.WithCancel(ctx)
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, BaseContext: func(net.Listener) context.Context { return ctx }}
	srv.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			if r.URL.Scheme != "http" || !p.allow(r.URL.String(), false) {
				http.Error(w, "blocked", 403)
				return
			}
			forward.ServeHTTP(w, r)
			return
		}
		upstream, e := p.dial(r.Context(), "https", r.Host)
		if e != nil {
			http.Error(w, "blocked", 403)
			return
		}
		defer upstream.Close()
		client, buf, e := http.NewResponseController(w).Hijack()
		if e != nil {
			return
		}
		defer client.Close()
		stop := context.AfterFunc(ctx, func() { client.Close(); upstream.Close() })
		defer stop()
		io.WriteString(client, "HTTP/1.1 200 OK\r\n\r\n")
		go func() { io.Copy(upstream, buf.Reader); upstream.Close() }()
		io.Copy(client, upstream)
	})
	go srv.Serve(l)
	return "http://" + l.Addr().String(), func() { cancel(); srv.Close(); tr.CloseIdleConnections() }, nil
}

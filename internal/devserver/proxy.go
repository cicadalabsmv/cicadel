package devserver

import (
	"bytes"
	"compress/gzip"
	"io"
	"mime"
	"net"
	"net/http"
	"net/http/httputil"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cicadalabsmv/cicadel/internal/devbrowser"
	"github.com/cicadalabsmv/cicadel/internal/verify"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
)

type phase string

const (
	starting     phase = "starting"
	rebuilding   phase = "rebuilding"
	ready        phase = "ready"
	buildError   phase = "build_error"
	startupError phase = "startup_error"
)

// State, routing and stream subscriptions share a lock so a browser can never
// miss a transition between reading the current state and subscribing.
type proxy struct {
	root                string
	hold                time.Duration
	mu                  sync.Mutex
	state               phase
	gate                chan struct{}
	problem             *problem
	upstream            http.Handler
	clients             map[chan event]struct{}
	revision            uint64
	changed             chan struct{}
	readyAt             time.Time
	restart             chan steps
	childPID            int
	allowMutate         bool
	mcp                 http.Handler
	addr, token, binary string
	history             buffers
	telemetryLimit      limiter
	inspection          inspectCache
	browser             devbrowser.Pool
}

func newProxy(root string, hold time.Duration) *proxy {
	token := newToken()
	return &proxy{
		root: root, hold: hold, token: token, state: starting,
		gate: make(chan struct{}), changed: make(chan struct{}), restart: make(chan steps, 1),
		clients: make(map[chan event]struct{}),
		history: buffers{root: root, scrub: verify.NewSecretScrubber(root).WithValues(token)},
	}
}

func (p *proxy) notify() {
	close(p.changed)
	p.changed = make(chan struct{})
}

func (p *proxy) begin() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.state = rebuilding
	p.notify()
	p.problem = nil
	if p.gate == nil {
		p.gate = make(chan struct{})
	}
	p.broadcast("rebuilding")
}

func (p *proxy) release() {
	if p.gate != nil {
		close(p.gate)
		p.gate = nil
	}
}

func (p *proxy) fail(problem *problem) {
	clean := p.history.cleaner()
	safe := *problem
	safe.File = clean(problem.File)
	safe.Message = clean(problem.Message)
	safe.Excerpt = clean(problem.Excerpt)
	problem = &safe
	p.mu.Lock()
	defer p.mu.Unlock()
	p.history.failure(problem)
	p.state = problem.State
	p.notify()
	p.problem = problem
	p.release()
	p.broadcast(strings.ReplaceAll(string(p.state), "_", "-"))
}

func (p *proxy) publish(addr string, assets assets, reload bool) {
	handler := reverse(addr)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.upstream = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !p.local(r) || !assets.serve(w, r) {
			handler.ServeHTTP(w, r)
		}
	})
	p.state = ready
	p.readyAt = time.Now()
	p.notify()
	p.problem = nil
	p.revision++
	p.release()
	if reload {
		p.broadcast("reload")
	} else {
		p.broadcast("css-update")
	}
	p.broadcast("ready")
}

// Dev-only resources can include project source. Don't expose these via an
// arbitrary Host pointing at loopback (DNS rebinding).
func (p *proxy) local(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		host = r.Host
	}
	if strings.EqualFold(host, "localhost") || net.ParseIP(strings.Trim(host, "[]")).IsLoopback() {
		return true
	}
	allowed := strings.Split(projectEnv(p.root, "CICADEL_ALLOWED_HOSTS"), ",")
	for i := range allowed {
		allowed[i] = strings.TrimSpace(allowed[i])
	}
	return settings.MatchAllowedHost(r.Host, allowed)
}

func (p *proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, devPath) {
		if !p.trusted(r) {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		p.dev(w, r)
		return
	}
	var timer *time.Timer
	for {
		p.mu.Lock()
		gate, problem, upstream := p.gate, p.problem, p.upstream
		p.mu.Unlock()
		if gate == nil {
			if problem != nil {
				if !p.local(r) {
					http.Error(w, "Invalid host", http.StatusBadRequest)
					return
				}
				problem.serve(w, r)
			} else {
				p.history.proxyRequest(upstream, w, r)
			}
			return
		}
		if timer == nil {
			timer = time.NewTimer(p.hold)
			defer timer.Stop()
		}
		select {
		case <-r.Context().Done():
			return
		case <-timer.C:
			problemTimeout.serve(w, r)
			return
		case <-gate:
		}
	}
}

func reverse(addr string) http.Handler {
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = "http"
			pr.Out.URL.Host = addr
			pr.Out.Host = pr.In.Host
			pr.SetXForwarded()
			for _, key := range []string{"X-Forwarded-For", "X-Forwarded-Proto"} {
				if v := pr.In.Header.Values(key); len(v) > 0 {
					pr.Out.Header[key] = v
				}
			}
			pr.Out.Header.Set("Accept-Encoding", "identity")
		},
		ModifyResponse: inject,
	}
}

const clientScript = `<script defer src="/_cicadel/dev/client.js"></script>`

// Install listeners before authored scripts and resource loads in ordinary
// documents. Fragments retain the deferred end-of-body fallback.
var documentHead = regexp.MustCompile(`(?i)^\s*(?:<!doctype html>\s*)?(?:<html(?:\s[^>]*)?>\s*)?<head>`)

func inject(res *http.Response) error {
	r := res.Request
	media, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if media != "text/html" || r.Method == "HEAD" || strings.EqualFold(r.Header.Get("HX-Request"), "true") ||
		res.StatusCode < 200 || res.StatusCode == 204 || res.StatusCode == 304 || res.StatusCode == 206 {
		return nil
	}
	var body io.Reader = res.Body
	switch strings.ToLower(res.Header.Get("Content-Encoding")) {
	case "", "identity":
	case "gzip":
		gz, err := gzip.NewReader(res.Body)
		if err != nil {
			return err
		}
		defer gz.Close()
		body = gz
	default:
		return nil // Never splice into an unknown compressed representation.
	}
	defer res.Body.Close()
	html, err := io.ReadAll(body)
	if err != nil {
		return err
	}
	if !bytes.Contains(html, []byte(clientScript)) {
		// Case folding the whole page could change UTF-8 byte offsets.
		i := len(html)
		for end := len(html); end > 0; {
			end = bytes.LastIndexByte(html[:end], '<')
			if end < 0 {
				break
			}
			if len(html)-end >= 7 && bytes.EqualFold(html[end:end+7], []byte("</body>")) {
				i = end
				break
			}
		}
		script := clientScript
		if head := documentHead.FindIndex(html); head != nil {
			i = head[1]
			script = strings.Replace(script, " defer", "", 1)
		}
		if res.StatusCode >= 500 {
			script = strings.Replace(script, "<script", "<script data-status=\""+strconv.Itoa(res.StatusCode)+"\"", 1)
		}
		html = slices.Insert(html, i, []byte(script)...)
	}
	res.Body = io.NopCloser(bytes.NewReader(html))
	res.ContentLength = int64(len(html))
	res.Header.Set("Content-Length", strconv.Itoa(len(html)))
	res.Header.Del("Content-Encoding")
	res.Header.Del("ETag")
	res.Header.Del("Last-Modified")
	res.Header.Set("Cache-Control", "no-store")
	return nil
}

package devserver

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cicadalabsmv/cicadel/internal/diagnostics"
)

func (p *proxy) control(w http.ResponseWriter, r *http.Request, name string) {
	if name != "telemetry" && !p.authorized(r) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		http.Error(w, "Bearer token required", 401)
		return
	}
	if name == "mcp" && p.mcp != nil {
		p.mcp.ServeHTTP(w, r)
		return
	}
	method := "GET"
	switch name {
	case "telemetry", "clear", "restart", "browser/screenshot", "browser/snapshot", "browser/check", "browser/interact":
		method = "POST"
	case "status", "inspect", "errors", "logs", "requests":
	default:
		http.NotFound(w, r)
		return
	}
	if r.Method != method {
		w.Header().Set("Allow", method)
		http.Error(w, "method not allowed", 405)
		return
	}
	if kind, ok := strings.CutPrefix(name, "browser/"); ok {
		p.browserControl(w, r, kind)
		return
	}
	if name == "telemetry" {
		p.telemetry(w, r)
		return
	}
	q := r.URL.Query()
	var result any
	var err error
	switch name {
	case "clear":
		p.history.reset()
		w.WriteHeader(204)
		return
	case "restart":
		plan := full
		if q.Get("rebuild") == "false" {
			plan = relaunch | reload
		} else if q.Has("rebuild") && q.Get("rebuild") != "true" {
			http.Error(w, "invalid rebuild", 400)
			return
		}
		if q.Has("clear_buffers") && q.Get("clear_buffers") != "true" && q.Get("clear_buffers") != "false" {
			http.Error(w, "invalid clear_buffers", 400)
			return
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		if len(p.restart) > 0 || (plan != full && p.state != ready) {
			http.Error(w, "restart unavailable", 409)
			return
		}
		if q.Get("clear_buffers") == "true" {
			p.history.reset()
		}
		p.restart <- plan
		w.WriteHeader(202)
		return
	case "inspect":
		result, err = p.inspect(r.Context())
		if err != nil {
			http.Error(w, err.Error(), 503)
			return
		}
	case "status":
		result, err = p.status(r.Context(), q)
	default:
		result, err = p.history.list(name, q)
	}
	if err != nil {
		http.Error(w, "invalid query parameters", 400)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(result)
}

type statusReport struct {
	Running         bool           `json:"running"`
	Generation      uint64         `json:"generation"`
	ChildPID        int            `json:"child_pid"`
	ErrorCounts     map[string]int `json:"error_counts"`
	State           phase          `json:"state"`
	ReadyGeneration uint64         `json:"ready_generation"`
	Error           *problem       `json:"error,omitempty"`
	TimedOut        bool           `json:"timed_out,omitempty"`
}

func number(q url.Values, key string, fallback uint64) (uint64, error) {
	if !q.Has(key) {
		return fallback, nil
	}
	return strconv.ParseUint(q.Get(key), 10, 64)
}

// Snapshot and subscribe under the same lock. Only a state transition or the
// settle/deadline timer can wake a waiter, even for a future generation.
func (p *proxy) status(ctx context.Context, q url.Values) (statusReport, error) {
	wait, err := time.ParseDuration(cmp.Or(q.Get("wait"), "0s"))
	generation, e1 := number(q, "min_gen", 0)
	settle, e2 := number(q, "settle_ms", 0)
	if err != nil || e1 != nil || e2 != nil || wait < 0 || wait > time.Hour || settle > 3600000 {
		return statusReport{}, errors.New("invalid wait")
	}
	deadline := time.Now().Add(wait)
	for {
		p.mu.Lock()
		result := statusReport{Running: true, State: p.state, Generation: p.revision, ReadyGeneration: p.revision, ChildPID: p.childPID, Error: p.problem}
		if p.state != ready {
			result.Generation++
		}
		result.ErrorCounts = p.history.errorCounts()
		changed, stable := p.changed, p.readyAt.Add(time.Duration(settle)*time.Millisecond)
		p.mu.Unlock()
		if wait == 0 || result.State == buildError || result.State == startupError {
			return result, nil
		}
		wake := deadline
		if result.State == ready && result.ReadyGeneration >= generation {
			if time.Until(stable) <= 0 {
				return result, nil
			}
			if stable.Before(wake) {
				wake = stable
			}
		}
		if time.Until(deadline) <= 0 {
			result.TimedOut = true
			return result, nil
		}
		timer := time.NewTimer(time.Until(wake))
		select {
		case <-ctx.Done():
			timer.Stop()
			return result, ctx.Err()
		case <-changed:
			timer.Stop()
		case <-timer.C:
		}
	}
}

func (b *buffers) errorCounts() map[string]int {
	b.mu.Lock()
	defer b.mu.Unlock()
	counts := map[string]int{"build": 0, "startup": 0, "runtime": len(b.runtime.items), "browser": len(b.browser.items)}
	for _, err := range b.build.items {
		if err.Type == string(startupError) {
			counts["startup"]++
		} else {
			counts["build"]++
		}
	}
	return counts
}

func filtered[T any](items []T, limit uint64, seq func(T) uint64, match func(T) bool) []T {
	rows := []T{}
	for _, v := range items {
		if match(v) {
			rows = append(rows, v)
		}
	}
	slices.SortFunc(rows, func(a, b T) int { return cmp.Compare(seq(a), seq(b)) })
	return rows[max(0, len(rows)-int(limit)):]
}

func (b *buffers) list(name string, q url.Values) (any, error) {
	defaults := map[string]uint64{"logs": 200, "requests": 100, "errors": 50}
	limit, e1 := number(q, "limit", defaults[name])
	since, e2 := number(q, "since_seq", 0)
	status, e3 := number(q, "status_min", 0)
	if e1 != nil || e2 != nil || e3 != nil || limit < 1 || limit > 1000 || status > 599 {
		return nil, errors.New("invalid filter")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var result any
	switch name {
	case "logs":
		stream, level := q.Get("stream"), q.Get("level")
		if stream != "" && stream != "app" && stream != "build" {
			return nil, errors.New("invalid stream")
		}
		result = filtered(b.logs.items, limit, func(v logEntry) uint64 { return v.Seq }, func(v logEntry) bool {
			return v.Seq > since && (stream == "" || stream == v.Stream) && (level == "" || strings.EqualFold(level, v.Level))
		})
	case "requests":
		prefix := q.Get("path_prefix")
		result = filtered(b.requests.items, limit, func(v requestEntry) uint64 { return v.Seq }, func(v requestEntry) bool {
			return v.Seq > since && uint64(v.Status) >= status && strings.HasPrefix(v.Path, prefix)
		})
	case "errors":
		kind := cmp.Or(q.Get("kind"), "all")
		if !slices.Contains([]string{"all", "build", "startup", "runtime", "browser"}, kind) {
			return nil, errors.New("invalid kind")
		}
		result = filtered(slices.Concat(b.build.items, b.runtime.items, b.browser.items), limit, func(v finding) uint64 { return v.Seq }, func(v finding) bool {
			return v.Seq > since && (kind == "all" || kind == v.Kind || kind == "startup" && v.Type == string(startupError))
		})
	}
	return map[string]any{name: result}, nil
}

type inspectCache struct {
	sync.Mutex
	generation uint64
	data       any
}

func (p *proxy) inspect(ctx context.Context) (any, error) {
	c := &p.inspection
	c.Lock()
	defer c.Unlock()
	p.mu.Lock()
	state, generation, binary := p.state, p.revision, p.binary
	p.mu.Unlock()
	if state != ready || binary == "" {
		return nil, errors.New("application not ready")
	}
	if c.generation == generation {
		return c.data, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "describe", "--json")
	cmd.Dir = p.root
	out, err := cmd.Output()
	var data any
	decoder := json.NewDecoder(bytes.NewReader(out))
	decoder.UseNumber()
	if err != nil || decoder.Decode(&data) != nil {
		return nil, errors.New("application describe --json failed")
	}
	c.data = diagnostics.ScrubJSON(data, p.history.cleaner())
	c.generation = generation
	return c.data, nil
}

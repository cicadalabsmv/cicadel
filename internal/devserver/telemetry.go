package devserver

import (
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"
)

type limiter struct {
	sync.Mutex
	clients map[string][]time.Time
}

// Each tab has a sliding one-second window. Bound the client table as well.
func (l *limiter) allow(client string) bool {
	l.Lock()
	defer l.Unlock()
	if l.clients == nil {
		l.clients = make(map[string][]time.Time)
	}
	now := time.Now()
	cutoff := now.Add(-time.Second)
	if len(l.clients) >= 512 {
		for id, list := range l.clients {
			if !list[len(list)-1].After(cutoff) {
				delete(l.clients, id)
			}
		}
		if l.clients[client] == nil && len(l.clients) >= 512 {
			return false
		}
	}
	times := l.clients[client]
	for len(times) > 0 && !times[0].After(cutoff) {
		times = times[1:]
	}
	if len(times) >= 50 {
		return false
	}
	l.clients[client] = append(times, now)
	return true
}

func (p *proxy) telemetry(w http.ResponseWriter, r *http.Request) {
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if media != "application/json" {
		http.Error(w, "JSON required", 415)
		return
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<10))
	if err != nil {
		http.Error(w, "telemetry too large", 413)
		return
	}
	var event struct {
		Client  string `json:"client"`
		Type    string `json:"type"`
		URL     string `json:"url"`
		Message string `json:"message"`
		Stack   string `json:"stack"`
		Status  int    `json:"status"`
	}
	if json.Unmarshal(data, &event) != nil || event.Type == "" || len(event.Client) > 128 {
		http.Error(w, "invalid event", 400)
		return
	}
	u, err := url.Parse(event.URL)
	if err != nil {
		http.Error(w, "invalid URL", 400)
		return
	}
	if strings.HasPrefix(path.Clean("/"+u.Path)+"/", devPath) {
		w.WriteHeader(204)
		return
	}
	if !p.telemetryLimit.allow(event.Client) {
		http.Error(w, "too many events", 429)
		return
	}
	b := &p.history
	clean := b.cleaner()
	f := finding{Kind: "browser", Type: clean(event.Type), Path: clean(u.Path), Message: clean(event.Message), Stack: clean(event.Stack), Status: event.Status}
	b.mu.Lock()
	f.stamp = b.stamp()
	b.browser.push(f, 256)
	b.mu.Unlock()
	w.WriteHeader(204)
}

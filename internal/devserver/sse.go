package devserver

import (
	"embed"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/cicadalabsmv/cicadel/internal/devserver/devcontrol"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
)

const devPath = devcontrol.Prefix

//go:embed assets/client.js assets/client.css
var clientFS embed.FS

type event struct {
	Name     string   `json:"-"`
	State    phase    `json:"state"`
	Revision uint64   `json:"revision"`
	Error    *problem `json:"error,omitempty"`
}

func (p *proxy) broadcast(name string) {
	e := event{name, p.state, p.revision, p.problem}
	for ch := range p.clients {
		select {
		case ch <- e:
		default:
			// A slow tab must not block a build. EventSource reconnects and
			// receives the latest revision and diagnostics.
			delete(p.clients, ch)
			close(ch)
		}
	}
}

func (p *proxy) dev(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", settings.DefaultContentSecurityPolicy)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	name := strings.TrimPrefix(r.URL.Path, devPath)
	if name != "client.js" && name != "client.css" && name != "events" {
		p.control(w, r, name)
		return
	}
	if r.Method != "GET" {
		http.Error(w, "GET required", 405)
		return
	}
	switch name {
	case "events":
		p.events(w, r)
	case "client.js", "client.css":
		kind := "text/javascript"
		if name == "client.css" {
			kind = "text/css"
		}
		w.Header().Set("Content-Type", kind+"; charset=utf-8")
		data, _ := clientFS.ReadFile("assets/" + name)
		w.Write(data)
	}
}

func (p *proxy) events(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	ch := make(chan event, 16)
	p.mu.Lock()
	p.clients[ch] = struct{}{}
	ch <- event{"connected", p.state, p.revision, p.problem}
	p.mu.Unlock()
	defer func() { p.mu.Lock(); delete(p.clients, ch); p.mu.Unlock() }()
	rc := http.NewResponseController(w)
	for {
		select {
		case <-r.Context().Done():
			return
		case e, ok := <-ch:
			if !ok {
				return
			}
			data, _ := json.Marshal(e)
			if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e.Name, data); err != nil || rc.Flush() != nil {
				return
			}
		}
	}
}

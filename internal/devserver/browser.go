package devserver

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"time"

	"github.com/cicadalabsmv/cicadel/internal/devbrowser"
	"github.com/cicadalabsmv/cicadel/internal/diagnostics"
)

func (p *proxy) browserControl(w http.ResponseWriter, r *http.Request, kind string) {
	var req devbrowser.Request
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF || req.Validate(kind) != nil {
		http.Error(w, "invalid browser request", 400)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 115*time.Second)
	defer cancel()
	status, err := p.status(ctx, url.Values{"wait": {"15s"}})
	if err != nil || status.State != ready {
		http.Error(w, "application not ready, inspect dev errors", 503)
		return
	}
	var cookie *http.Cookie
	if req.As != "" {
		cookie, err = p.devSession(ctx, req.As)
		if err != nil {
			http.Error(w, err.Error(), 403)
			return
		}
	}
	p.history.mu.Lock()
	since := p.history.seq
	p.history.mu.Unlock()
	result, err := p.browser.Run(ctx, "http://"+p.addr, kind, req, cookie)
	if err != nil {
		http.Error(w, p.history.cleaner()(err.Error()), 400)
		return
	}
	p.history.mu.Lock()
	for i := range result.Reports {
		report := &result.Reports[i]
		for _, f := range p.history.runtime.items {
			if f.Seq > since && report.IDs[f.RequestID] {
				report.ServerErrors = append(report.ServerErrors, f)
			}
		}
	}
	p.history.mu.Unlock()
	scrubReports(&result, p.root, p.token, req.Password)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(result)
}

func scrubReports(res *devbrowser.Result, dir string, secrets ...string) {
	clean := diagnostics.NewSecretScrubber(dir).WithValues(secrets...).Scrub
	for i := range res.Reports {
		r := &res.Reports[i]
		r.Snapshot = clean(r.Snapshot)
		r.Path = clean(r.Path)
		r.RequestID = clean(r.RequestID)
		for _, list := range [][]string{r.Console, r.Failures, r.Exceptions, r.Broken, r.Issues, r.Summary.Alerts, r.Summary.Landmarks} {
			for j, s := range list {
				list[j] = clean(s)
			}
		}
		for j, s := range r.Steps {
			r.Steps[j].Error = clean(s.Error)
		}
	}
}

func (p *proxy) devSession(ctx context.Context, email string) (*http.Cookie, error) {
	p.mu.Lock()
	binary := p.binary
	p.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "dev-session", "--user", email)
	cmd.Dir = p.root
	data, err := cmd.Output()
	var c http.Cookie
	if err != nil || json.Unmarshal(data, &c) != nil || c.Name == "" || c.Value == "" || !c.HttpOnly || !c.Expires.After(time.Now()) {
		return nil, errors.New("dev-session refused: check project command, Debug, CICADEL_DEV_AUTH=1, SecureRedirect off, loopback address, shared session store and account")
	}
	return &c, nil
}

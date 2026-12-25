package devbrowser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

var errNavigation = errors.New("blocked non-application navigation")

type page struct {
	ctx context.Context
	c   *client
	policy
	session, frame string
	report         Report
	pending        map[string]string
	loaded         bool
	changed        time.Time
}

// Authentication may visit a page with different CSP and network failures.
// Correlate only requests made by the actual capture or interaction.
func (p *page) resetDiagnostics() {
	p.report = Report{Viewport: p.report.Viewport, DPR: p.report.DPR, IDs: map[string]bool{},
		Console: []string{}, Exceptions: []string{}, Failures: []string{}, ServerErrors: []any{}, Issues: []string{}}
}

func (p *page) call(method string, args params, out any) error {
	return p.c.call(p.ctx, p, method, args, out)
}

func (p *page) eval(js string, out any) error {
	var result struct {
		Result           struct{ Value json.RawMessage }
		ExceptionDetails json.RawMessage
	}
	if err := p.call("Runtime.evaluate", params{"expression": js, "returnByValue": true, "awaitPromise": true, "userGesture": true}, &result); err != nil {
		return err
	}
	if len(result.ExceptionDetails) > 0 {
		return errors.New("page evaluation failed (check selector and element type)")
	}
	if out != nil {
		return json.Unmarshal(result.Result.Value, out)
	}
	return nil
}

func jsString(s string) string { b, _ := json.Marshal(s); return string(b) }
func pathOf(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		return u.EscapedPath()
	}
	return ""
}

func add(items *[]string, value string) {
	if len(*items) < 64 {
		*items = append(*items, value[:min(len(value), 1024)])
	}
}

func (p *page) event(m message) error {
	var e struct {
		RequestID, Type, ResourceType, FrameID, ErrorText string
		Request                                           struct{ URL string }
		Response                                          struct {
			URL     string
			Status  int
			Headers map[string]any
		}
		Entry struct{ Level, Text string }
		Frame struct{ ID, ParentID, URL string }
		Args  []struct {
			Value       any
			Description string
		}
		ExceptionDetails struct {
			Text      string
			Exception struct{ Description string }
		}
	}
	if err := json.Unmarshal(m.Params, &e); err != nil {
		return err
	}
	r := &p.report
	switch m.Method {
	case "Fetch.requestPaused":
		args := params{"requestId": e.RequestID}
		if !p.allow(e.Request.URL, e.ResourceType == "Document") {
			args["errorReason"] = "BlockedByClient"
			return p.c.send(p.session, "Fetch.failRequest", args)
		}
		return p.c.send(p.session, "Fetch.continueRequest", args)
	case "Network.requestWillBeSent":
		if pathOf(e.Request.URL) != "/_cicadel/dev/events" {
			p.pending[e.RequestID] = pathOf(e.Request.URL)
			p.changed = time.Now()
		} else {
			delete(p.pending, e.RequestID)
		}
	case "Network.loadingFailed", "Network.loadingFinished":
		if path, ok := p.pending[e.RequestID]; ok {
			if e.ErrorText != "" {
				add(&r.Failures, e.ErrorText+" "+path)
			}
			delete(p.pending, e.RequestID)
			p.changed = time.Now()
		}
	case "Network.responseReceived":
		var id string
		for k, v := range e.Response.Headers {
			if strings.EqualFold(k, "X-Request-ID") {
				id, _ = v.(string)
			}
		}
		if id != "" && p.allow(e.Response.URL, true) {
			r.IDs[id] = true
		}
		if e.Type == "Document" && e.FrameID == p.frame {
			r.Status = e.Response.Status
			r.RequestID = id
		}
		if e.Response.Status >= 400 {
			add(&r.Failures, fmt.Sprintf("%d %s", e.Response.Status, pathOf(e.Response.URL)))
		}
	case "Runtime.consoleAPICalled":
		if e.Type == "error" || e.Type == "assert" {
			var parts []string
			for _, a := range e.Args {
				if a.Description != "" {
					parts = append(parts, a.Description)
				} else {
					parts = append(parts, fmt.Sprint(a.Value))
				}
			}
			add(&r.Console, strings.Join(parts, " "))
		}
	case "Runtime.exceptionThrown":
		s := e.ExceptionDetails.Exception.Description
		if s == "" {
			s = e.ExceptionDetails.Text
		}
		add(&r.Exceptions, s)
	case "Log.entryAdded":
		if e.Entry.Level == "error" {
			add(&r.Console, e.Entry.Text)
		}
	case "Page.frameNavigated":
		if e.Frame.ParentID == "" {
			if !p.allow(e.Frame.URL, true) {
				return errNavigation
			}
			p.frame = e.Frame.ID
			p.loaded = false
		}
	case "Page.loadEventFired":
		p.loaded = true
	}
	return nil
}

func (p *page) navigate(path string) error {
	target, err := p.target(path)
	if err != nil {
		return err
	}
	var result struct{ ErrorText, LoaderID string }
	loaded := p.loaded
	p.loaded = false
	p.changed = time.Now()
	if err = p.call("Page.navigate", params{"url": target}, &result); err != nil {
		return err
	}
	if result.ErrorText != "" {
		return errors.New("navigation failed: " + result.ErrorText)
	}
	if result.LoaderID == "" {
		p.loaded = loaded
	}
	return p.wait("")
}

// Keep servicing interception while waiting. Runtime evaluation acts as a
// barrier for events emitted before each check, including form navigations.
func (p *page) wait(selector string) error {
	for {
		var ready bool
		js := "document.readyState==='complete'"
		if selector != "" {
			js += " && !!document.querySelector(" + jsString(selector) + ")"
		}
		err := p.eval(js, &ready)
		if err != nil && !strings.Contains(err.Error(), "context was destroyed") && !strings.Contains(err.Error(), "Cannot find context") {
			return err
		}
		if ready && p.loaded && len(p.pending) == 0 && time.Since(p.changed) >= 100*time.Millisecond {
			if err = p.eval("document.fonts.ready.then(()=>new Promise(resolve=>requestAnimationFrame(()=>requestAnimationFrame(()=>resolve(true)))))", nil); err != nil {
				return err
			}
			if p.loaded && len(p.pending) == 0 && time.Since(p.changed) >= 100*time.Millisecond {
				return nil
			}
		}
		select {
		case <-p.ctx.Done():
			return fmt.Errorf("waiting for page load, idle and selector: %w", p.ctx.Err())
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func (p *page) step(s Step) error {
	if s.Action == "navigate" {
		return p.navigate(s.Path)
	}
	if s.Action == "wait_selector" {
		return p.wait(s.Selector)
	}
	if s.Action == "wait_idle" {
		return p.wait("")
	}
	element := "document.querySelector(" + jsString(s.Selector) + ")"
	p.changed = time.Now()
	switch s.Action {
	case "click":
		var pos struct{ X, Y float64 }
		if err := p.eval("(()=>{const e="+element+"; e.scrollIntoView({block:'center'});const b=e.getBoundingClientRect();if(!b.width||!b.height)throw Error();return {x:b.left+b.width/2,y:b.top+b.height/2}})()", &pos); err != nil {
			return err
		}
		for _, event := range []string{"mousePressed", "mouseReleased"} {
			if err := p.call("Input.dispatchMouseEvent", params{"type": event, "x": pos.X, "y": pos.Y, "button": "left", "clickCount": 1}, nil); err != nil {
				return err
			}
		}
	case "fill":
		if err := p.eval("(()=>{const e="+element+";e.focus();e.select();if(!e.matches('input,textarea'))throw Error()})()", nil); err != nil {
			return err
		}
		if err := p.call("Input.insertText", params{"text": s.Value}, nil); err != nil {
			return err
		}
	case "select":
		if err := p.eval("(()=>{const e="+element+",v="+jsString(s.Value)+";if(!e.matches('select'))throw Error();e.value=v;if(e.value!==v)throw Error();for (const t of ['input','change'])e.dispatchEvent(new Event(t,{bubbles:true}))})()", nil); err != nil {
			return err
		}
	case "submit":
		if err := p.eval(element+".requestSubmit()", nil); err != nil {
			return err
		}
	}
	return p.wait("")
}

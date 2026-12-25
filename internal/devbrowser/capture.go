package devbrowser

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

func (b *Pool) capture(p *page, path, kind string, r Request, cookie *http.Cookie) (png []byte, err error) {
	proxy, closeProxy, err := p.proxy(p.ctx)
	if err != nil {
		return nil, err
	}
	defer closeProxy()
	var target struct{ BrowserContextID, TargetID, SessionID string }
	if err = p.c.call(p.ctx, nil, "Target.createBrowserContext", params{"disposeOnDetach": true, "proxyServer": proxy, "proxyBypassList": "<-loopback>"}, &target); err != nil {
		return nil, err
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		err = errors.Join(err, p.c.call(ctx, nil, "Target.disposeBrowserContext", params{"browserContextId": target.BrowserContextID}, nil))
	}()
	if err = p.c.call(p.ctx, nil, "Target.createTarget", params{"url": "about:blank", "browserContextId": target.BrowserContextID}, &target); err != nil {
		return nil, err
	}
	if err = p.c.call(p.ctx, nil, "Target.attachToTarget", params{"targetId": target.TargetID, "flatten": true}, &target); err != nil {
		return nil, err
	}
	p.session = target.SessionID
	p.frame = target.TargetID
	for _, domain := range []string{"Network", "Runtime", "Log", "Page", "DOM", "Accessibility", "Fetch"} {
		if err = p.call(domain+".enable", nil, nil); err != nil {
			return nil, err
		}
	}
	if cookie != nil {
		if err = p.setCookie(*cookie); err != nil {
			return nil, err
		}
	}
	size := p.report.Viewport
	if err = p.call("Emulation.setDeviceMetricsOverride", params{"width": size.Width, "height": size.Height, "deviceScaleFactor": r.DPR, "mobile": size.Width <= 390}, nil); err != nil {
		return nil, err
	}
	if err = p.call("Emulation.setEmulatedMedia", params{"features": []params{{"name": "prefers-color-scheme", "value": r.ColorScheme}}}, nil); err != nil {
		return nil, err
	}
	if r.LoginEmail != "" {
		if err = b.login(p, r); err != nil {
			return nil, err
		}
		p.resetDiagnostics()
	}
	if err = p.navigate(path); err != nil {
		return nil, err
	}
	for _, s := range r.Steps {
		// Leave time for final diagnostics if a selector never appears.
		parent := p.ctx
		deadline, _ := parent.Deadline()
		stepCtx, cancel := context.WithDeadline(parent, deadline.Add(-2*time.Second))
		p.ctx = stepCtx
		e := p.step(s)
		cancel()
		p.ctx = parent
		if errors.Is(e, errNavigation) {
			return nil, e
		}
		step := StepResult{Action: s.Action, OK: e == nil}
		if e != nil {
			step.Error = e.Error()
			p.report.Issues = append(p.report.Issues, "step_failed")
		}
		p.report.Steps = append(p.report.Steps, step)
		if e != nil {
			break
		}
	}
	if r.WaitSelector != "" && len(p.report.Issues) == 0 {
		if err = p.wait(r.WaitSelector); err != nil {
			return nil, err
		}
	}
	if err = p.eval(diagnostics, &p.report); err != nil {
		return nil, err
	}
	if kind == "snapshot" {
		p.report.Snapshot, err = p.snapshot(r.Selector)
		return nil, err
	}
	if kind != "screenshot" && !r.Screenshot {
		return nil, nil
	}
	args := params{"format": "png", "captureBeyondViewport": false}
	if r.FullPage || r.Selector != "" {
		var clip struct{ X, Y, Width, Height float64 }
		clip.Width = float64(p.report.Document.Width)
		clip.Height = float64(p.report.Document.Height)
		if r.Selector != "" {
			if err = p.eval("(()=>{const b=document.querySelector("+jsString(r.Selector)+").getBoundingClientRect();return {x:b.x+scrollX,y:b.y+scrollY,width:b.width,height:b.height}})()", &clip); err != nil {
				return nil, err
			}
		}
		if clip.Width <= 0 || clip.Height <= 0 || clip.Width*clip.Height*r.DPR*r.DPR > 32e6 {
			return nil, errors.New("empty or oversized screenshot region")
		}
		args["captureBeyondViewport"] = true
		args["clip"] = params{"x": clip.X, "y": clip.Y, "width": clip.Width, "height": clip.Height, "scale": 1}
	}
	var shot struct{ Data []byte }
	err = p.call("Page.captureScreenshot", args, &shot)
	return shot.Data, err
}

const diagnostics = `(()=>{
const all=s=>Array.from(document.querySelectorAll(s)), root=document.documentElement;
return {path:location.pathname,document:{width:root.scrollWidth,height:root.scrollHeight},
 horizontal_overflow:root.scrollWidth>root.clientWidth,
 stylesheets_loaded:all('link[rel~=stylesheet]').filter(e=>e.sheet).length,
 broken_images:all('img').filter(i=>i.complete&&!i.naturalWidth).slice(0,128).map(i=>{try{return new URL(i.src).pathname.slice(0,256)}catch{return "invalid image"}}),
 a11y_summary:{
 landmarks:all('main,header,footer,nav,aside,[role=main],[role=navigation],[role=banner],[role=contentinfo]').map(e=>e.role||e.localName),
 forms:all('form').map(f=>({method:f.method,has_csrf:Array.from(f.elements).some(e=>['csrf_token','csrfmiddlewaretoken','_csrf'].includes(e.name)&&!e.disabled&&!!e.value)})),
 alerts:all('[role=alert]').slice(0,128).map(e=>(e.innerText||"").slice(0,256))}}
})()`

type axNode struct {
	NodeID           string
	ChildIDs         []string
	BackendDOMNodeID int
	Ignored          bool
	Role, Name       struct{ Value string }
}

func (p *page) snapshot(selector string) (string, error) {
	var tree struct{ Nodes []axNode }
	var scope int
	if selector != "" {
		var doc struct {
			Root   struct{ NodeID int }
			NodeID int
			Node   struct{ BackendNodeID int }
		}
		if err := p.call("DOM.getDocument", nil, &doc); err != nil {
			return "", err
		}
		if err := p.call("DOM.querySelector", params{"nodeId": doc.Root.NodeID, "selector": selector}, &doc); err != nil {
			return "", err
		}
		if doc.NodeID == 0 {
			return "", errors.New("selector did not match")
		}
		if err := p.call("DOM.describeNode", params{"nodeId": doc.NodeID, "depth": 0}, &doc); err != nil {
			return "", err
		}
		scope = doc.Node.BackendNodeID
	}
	if err := p.call("Accessibility.getFullAXTree", nil, &tree); err != nil {
		return "", err
	}
	return prune(tree.Nodes, scope)
}

func prune(nodes []axNode, scope int) (string, error) {
	byID := map[string]axNode{}
	root := ""
	for i, n := range nodes {
		byID[n.NodeID] = n
		if scope == 0 && i == 0 || scope != 0 && n.BackendDOMNodeID == scope {
			root = n.NodeID
		}
	}
	if root == "" {
		return "", errors.New("selector has no accessibility node")
	}
	var out strings.Builder
	var visit func(string, int, string)
	visit = func(id string, depth int, parent string) {
		n, ok := byID[id]
		if !ok || out.Len() >= 64<<10 {
			return
		}
		delete(byID, id)
		role, name := n.Role.Value, strings.Join(strings.Fields(n.Name.Value), " ")
		if !n.Ignored && role != "" && role != "generic" && role != "none" && role != "InlineTextBox" && role != "RootWebArea" && !(role == "StaticText" && (name == "" || name == parent)) {
			fmt.Fprintf(&out, "%s%s\n", strings.Repeat(" ", min(depth, 12)), strings.TrimSpace(role+" "+name[:min(len(name), 512)]))
			depth++
			parent = name
		}
		for _, child := range n.ChildIDs {
			visit(child, depth, parent)
		}
	}
	visit(root, 0, "")
	return out.String(), nil
}

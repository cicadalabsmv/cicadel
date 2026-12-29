package e2e

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"
)

// CDPDriverOptions configures NewCDPDriver.
type CDPDriverOptions struct {
	ChromePath   string
	UseWebSocket bool
}

// CDPDriver manages a single isolated headless Chrome process and multiplexes
// concurrent Target browser contexts and pages over CDP.
type CDPDriver struct {
	conn       *cdpConn
	cmd        *exec.Cmd
	profileDir string

	mu       sync.Mutex
	closed   bool
	contexts map[string]*cdpContext
}

// NewCDPDriver launches one headless Chrome process with loopback-only network
// flags and an isolated temporary profile directory.
func NewCDPDriver(ctx context.Context, opts CDPDriverOptions) (*CDPDriver, error) {
	chromeBin, err := FindChrome(opts.ChromePath)
	if err != nil {
		return nil, err
	}
	profileDir, err := os.MkdirTemp("", "cicadel-e2e-chrome-*")
	if err != nil {
		return nil, fmt.Errorf("e2e: create temp Chrome profile: %w", err)
	}

	args := []string{
		"--headless",
		"--user-data-dir=" + profileDir,
		"--no-first-run",
		"--disable-background-networking",
		"--disable-extensions",
		"--disable-sync",
		"--no-default-browser-check",
		"--disable-quic",
		"--disable-dev-shm-usage",
		"--force-webrtc-ip-handling-policy=disable_non_proxied_udp",
		"--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1",
		"--disable-features=MediaRouter,OptimizationHints",
	}

	cmd := exec.Command(chromeBin, args...)
	var tr cdpTransport

	if opts.UseWebSocket || runtime.GOOS == "windows" {
		cmd.Args = append(cmd.Args, "--remote-debugging-address=127.0.0.1", "--remote-debugging-port=0", "about:blank")
		if err := cmd.Start(); err != nil {
			_ = os.RemoveAll(profileDir)
			return nil, fmt.Errorf("e2e: launch Chrome: %w", err)
		}
		ws, wsErr := connectChromeWS(ctx, profileDir)
		if wsErr != nil {
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
				_, _ = cmd.Process.Wait()
			}
			_ = os.RemoveAll(profileDir)
			return nil, wsErr
		}
		tr = ws
	} else {
		childIn, tx, pipeErr := os.Pipe()
		if pipeErr != nil {
			_ = os.RemoveAll(profileDir)
			return nil, fmt.Errorf("e2e: create CDP input pipe: %w", pipeErr)
		}
		rx, childOut, pipeErr := os.Pipe()
		if pipeErr != nil {
			_ = childIn.Close()
			_ = tx.Close()
			_ = os.RemoveAll(profileDir)
			return nil, fmt.Errorf("e2e: create CDP output pipe: %w", pipeErr)
		}
		cmd.Args = append(cmd.Args, "--remote-debugging-pipe", "about:blank")
		cmd.ExtraFiles = []*os.File{childIn, childOut}
		startErr := cmd.Start()
		_ = childIn.Close()
		_ = childOut.Close()
		if startErr != nil {
			_ = rx.Close()
			_ = tx.Close()
			_ = os.RemoveAll(profileDir)
			return nil, fmt.Errorf("e2e: launch Chrome: %w", startErr)
		}
		tr = newPipeTransport(rx, tx)
	}

	conn := newCDPConn(tr)
	d := &CDPDriver{
		conn:       conn,
		cmd:        cmd,
		profileDir: profileDir,
		contexts:   make(map[string]*cdpContext),
	}

	// Verify Chrome responds over CDP before returning.
	pingCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := conn.call(pingCtx, "", "Browser.getVersion", nil, nil); err != nil {
		_ = d.Close()
		return nil, fmt.Errorf("e2e: verify Chrome CDP handshake: %w", err)
	}

	return d, nil
}

// NewContext creates an isolated Chrome BrowserContext with separate cookies,
// localStorage, and sessionStorage inside the shared Chrome process.
func (d *CDPDriver) NewContext(ctx context.Context, opts ContextOptions) (BrowserContext, error) {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return nil, errors.New("e2e: CDPDriver is closed")
	}
	d.mu.Unlock()

	var resp struct {
		BrowserContextID string `json:"browserContextId"`
	}
	if err := d.conn.call(ctx, "", "Target.createBrowserContext", cdpParams{
		"disposeOnDetach": true,
	}, &resp); err != nil {
		return nil, err
	}
	bc := &cdpContext{
		driver:    d,
		contextID: resp.BrowserContextID,
		viewport:  opts.Viewport.normalized(),
		baseURL:   opts.BaseURL,
	}
	d.mu.Lock()
	d.contexts[resp.BrowserContextID] = bc
	d.mu.Unlock()
	return bc, nil
}

// Close disposes all contexts, terminates Chrome cleanly, and removes the
// temporary Chrome user-data-dir.
func (d *CDPDriver) Close() error {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return nil
	}
	d.closed = true
	ctxs := make([]*cdpContext, 0, len(d.contexts))
	for _, bc := range d.contexts {
		ctxs = append(ctxs, bc)
	}
	d.contexts = nil
	d.mu.Unlock()

	closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for _, bc := range ctxs {
		_ = bc.dispose(closeCtx)
	}

	var errs []error
	if d.conn != nil {
		_ = d.conn.call(closeCtx, "", "Browser.close", nil, nil)
		errs = append(errs, d.conn.close())
	}
	if d.cmd != nil && d.cmd.Process != nil {
		done := make(chan error, 1)
		go func() {
			done <- d.cmd.Wait()
		}()
		select {
		case <-done:
		case <-time.After(1500 * time.Millisecond):
			_ = d.cmd.Process.Kill()
			<-done
		}
	}
	if d.profileDir != "" {
		if err := os.RemoveAll(d.profileDir); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

type cdpContext struct {
	driver    *CDPDriver
	contextID string
	viewport  Viewport
	baseURL   string

	mu     sync.Mutex
	closed bool
	pages  []*cdpPage
}

func (bc *cdpContext) NewPage(ctx context.Context) (BrowserPage, error) {
	bc.mu.Lock()
	if bc.closed {
		bc.mu.Unlock()
		return nil, errors.New("e2e: browser context is closed")
	}
	bc.mu.Unlock()

	var created struct {
		TargetID string `json:"targetId"`
	}
	if err := bc.driver.conn.call(ctx, "", "Target.createTarget", cdpParams{
		"url":              "about:blank",
		"browserContextId": bc.contextID,
	}, &created); err != nil {
		return nil, err
	}

	var attached struct {
		SessionID string `json:"sessionId"`
	}
	if err := bc.driver.conn.call(ctx, "", "Target.attachToTarget", cdpParams{
		"targetId": created.TargetID,
		"flatten":  true,
	}, &attached); err != nil {
		_ = bc.driver.conn.call(ctx, "", "Target.closeTarget", cdpParams{"targetId": created.TargetID}, nil)
		return nil, err
	}

	p := &cdpPage{
		ctx:          bc,
		conn:         bc.driver.conn,
		targetID:     created.TargetID,
		sessionID:    attached.SessionID,
		frameID:      created.TargetID,
		listeners:    make(map[int]func(PageEvent)),
		requestPaths: make(map[string]string),
	}
	p.unsubCDP = bc.driver.conn.subscribe(p.sessionID, p.handleCDPMessage)

	for _, domain := range []string{"Page", "Runtime", "Network", "Log"} {
		if err := p.call(ctx, domain+".enable", nil, nil); err != nil {
			_ = p.Close()
			return nil, err
		}
	}
	if err := p.SetViewport(ctx, bc.viewport); err != nil {
		_ = p.Close()
		return nil, err
	}

	bc.mu.Lock()
	bc.pages = append(bc.pages, p)
	bc.mu.Unlock()
	return p, nil
}

func (bc *cdpContext) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	err := bc.dispose(ctx)
	bc.driver.mu.Lock()
	delete(bc.driver.contexts, bc.contextID)
	bc.driver.mu.Unlock()
	return err
}

func (bc *cdpContext) dispose(ctx context.Context) error {
	bc.mu.Lock()
	if bc.closed {
		bc.mu.Unlock()
		return nil
	}
	bc.closed = true
	pages := bc.pages
	bc.pages = nil
	bc.mu.Unlock()

	for _, p := range pages {
		_ = p.Close()
	}
	return bc.driver.conn.call(ctx, "", "Target.disposeBrowserContext", cdpParams{
		"browserContextId": bc.contextID,
	}, nil)
}

type cdpPage struct {
	ctx       *cdpContext
	conn      *cdpConn
	targetID  string
	sessionID string
	unsubCDP  func()

	mu           sync.Mutex
	closed       bool
	frameID      string
	loaded       bool
	currentURL   string
	nextSub      int
	listeners    map[int]func(PageEvent)
	requestPaths map[string]string
	onFrame      func(ScreencastFrame)
	recording    bool
}

func (p *cdpPage) rememberRequestPath(requestID, path string) {
	if requestID == "" || path == "" {
		return
	}
	p.mu.Lock()
	if p.requestPaths == nil {
		p.requestPaths = make(map[string]string)
	}
	if len(p.requestPaths) >= 1024 {
		clear(p.requestPaths)
	}
	p.requestPaths[requestID] = path
	p.mu.Unlock()
}

func (p *cdpPage) takeRequestPath(requestID string) string {
	if requestID == "" {
		return ""
	}
	p.mu.Lock()
	path := p.requestPaths[requestID]
	delete(p.requestPaths, requestID)
	p.mu.Unlock()
	return path
}

func (p *cdpPage) call(ctx context.Context, method string, args cdpParams, out any) error {
	return p.conn.call(ctx, p.sessionID, method, args, out)
}

func (p *cdpPage) handleCDPMessage(msg cdpMessage) {
	switch msg.Method {
	case "Page.screencastFrame":
		var ev struct {
			Data      string `json:"data"`
			SessionID int    `json:"sessionId"`
		}
		if err := json.Unmarshal(msg.Params, &ev); err != nil {
			return
		}
		// Acknowledge frame asynchronously so the CDP reader loop never blocks.
		go func(ackID int) {
			ackCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = p.call(ackCtx, "Page.screencastFrameAck", cdpParams{"sessionId": ackID}, nil)
		}(ev.SessionID)

		p.mu.Lock()
		cb := p.onFrame
		rec := p.recording
		p.mu.Unlock()
		if !rec || cb == nil || ev.Data == "" {
			return
		}
		jpegBytes, err := base64.StdEncoding.DecodeString(ev.Data)
		if err != nil || len(jpegBytes) == 0 {
			return
		}
		cb(ScreencastFrame{
			Data:      jpegBytes,
			Timestamp: time.Now(),
			SessionID: ev.SessionID,
		})

	case "Runtime.consoleAPICalled":
		var ev struct {
			Type string `json:"type"`
			Args []struct {
				Value       any    `json:"value"`
				Description string `json:"description"`
			} `json:"args"`
		}
		if err := json.Unmarshal(msg.Params, &ev); err != nil {
			return
		}
		if ev.Type == "error" || ev.Type == "assert" {
			parts := make([]string, 0, len(ev.Args))
			for _, a := range ev.Args {
				if a.Description != "" {
					parts = append(parts, a.Description)
				} else {
					parts = append(parts, fmt.Sprint(a.Value))
				}
			}
			p.emit(PageEvent{
				Kind:    EventConsoleError,
				Message: strings.Join(parts, " "),
			})
		}

	case "Runtime.exceptionThrown":
		var ev struct {
			ExceptionDetails struct {
				Text      string `json:"text"`
				Exception struct {
					Description string `json:"description"`
				} `json:"exception"`
			} `json:"exceptionDetails"`
		}
		if err := json.Unmarshal(msg.Params, &ev); err != nil {
			return
		}
		detail := ev.ExceptionDetails.Exception.Description
		if detail == "" {
			detail = ev.ExceptionDetails.Text
		}
		p.emit(PageEvent{
			Kind:    EventPageError,
			Message: detail,
		})

	case "Log.entryAdded":
		var ev struct {
			Entry struct {
				Level string `json:"level"`
				Text  string `json:"text"`
				URL   string `json:"url"`
			} `json:"entry"`
		}
		if err := json.Unmarshal(msg.Params, &ev); err != nil {
			return
		}
		if strings.EqualFold(ev.Entry.Level, "error") {
			p.emit(PageEvent{
				Kind:    EventConsoleError,
				Message: ev.Entry.Text,
				Path:    sanitizeURLPath(ev.Entry.URL),
			})
		}

	case "Network.requestWillBeSent":
		var ev struct {
			RequestID string `json:"requestId"`
			Request   struct {
				URL string `json:"url"`
			} `json:"request"`
		}
		if err := json.Unmarshal(msg.Params, &ev); err != nil {
			return
		}
		p.rememberRequestPath(ev.RequestID, sanitizeURLPath(ev.Request.URL))

	case "Network.responseReceived":
		var ev struct {
			FrameID  string `json:"frameId"`
			Type     string `json:"type"`
			Response struct {
				URL     string         `json:"url"`
				Status  int            `json:"status"`
				Headers map[string]any `json:"headers"`
			} `json:"response"`
		}
		if err := json.Unmarshal(msg.Params, &ev); err != nil {
			return
		}
		headers := make(map[string]string, len(ev.Response.Headers))
		for k, v := range ev.Response.Headers {
			headers[k] = fmt.Sprint(v)
		}
		p.mu.Lock()
		isMain := ev.Type == "Document" && (ev.FrameID == "" || ev.FrameID == p.frameID)
		p.mu.Unlock()
		p.emit(PageEvent{
			Kind:         EventHTTPResponse,
			URL:          ev.Response.URL,
			Path:         sanitizeURLPath(ev.Response.URL),
			Status:       ev.Response.Status,
			Headers:      headers,
			ResourceType: ev.Type,
			IsMainFrame:  isMain,
		})

	case "Network.loadingFinished":
		var ev struct {
			RequestID string `json:"requestId"`
		}
		if err := json.Unmarshal(msg.Params, &ev); err != nil {
			return
		}
		_ = p.takeRequestPath(ev.RequestID)

	case "Network.loadingFailed":
		var ev struct {
			RequestID string `json:"requestId"`
			ErrorText string `json:"errorText"`
			Canceled  bool   `json:"canceled"`
			Type      string `json:"type"`
		}
		if err := json.Unmarshal(msg.Params, &ev); err != nil {
			return
		}
		p.emit(PageEvent{
			Kind:         EventNetworkFailed,
			Path:         p.takeRequestPath(ev.RequestID),
			ErrorText:    ev.ErrorText,
			Canceled:     ev.Canceled,
			ResourceType: ev.Type,
		})

	case "Page.frameNavigated":
		var ev struct {
			Frame struct {
				ID       string `json:"id"`
				ParentID string `json:"parentId"`
				URL      string `json:"url"`
			} `json:"frame"`
		}
		if err := json.Unmarshal(msg.Params, &ev); err != nil {
			return
		}
		isMain := ev.Frame.ParentID == ""
		if isMain {
			p.mu.Lock()
			p.frameID = ev.Frame.ID
			p.currentURL = ev.Frame.URL
			p.mu.Unlock()
		}
		p.emit(PageEvent{
			Kind:        EventFrameNavigated,
			URL:         ev.Frame.URL,
			IsMainFrame: isMain,
		})

	case "Page.loadEventFired":
		p.mu.Lock()
		p.loaded = true
		p.mu.Unlock()
		p.emit(PageEvent{Kind: EventLoadFired})
	}
}

func (p *cdpPage) emit(ev PageEvent) {
	p.mu.Lock()
	cbs := make([]func(PageEvent), 0, len(p.listeners))
	for _, fn := range p.listeners {
		cbs = append(cbs, fn)
	}
	p.mu.Unlock()
	for _, fn := range cbs {
		fn(ev)
	}
}

func (p *cdpPage) OnEvent(fn func(PageEvent)) func() {
	p.mu.Lock()
	p.nextSub++
	id := p.nextSub
	p.listeners[id] = fn
	p.mu.Unlock()
	return func() {
		p.mu.Lock()
		delete(p.listeners, id)
		p.mu.Unlock()
	}
}

func (p *cdpPage) SetViewport(ctx context.Context, vp Viewport) error {
	vp = vp.normalized()
	return p.call(ctx, "Emulation.setDeviceMetricsOverride", cdpParams{
		"width":             vp.Width,
		"height":            vp.Height,
		"deviceScaleFactor": vp.DPR,
		"mobile":            vp.Mobile,
	}, nil)
}

func (p *cdpPage) Navigate(ctx context.Context, targetURL string) error {
	p.mu.Lock()
	prevLoaded := p.loaded
	p.loaded = false
	p.mu.Unlock()

	var res struct {
		FrameID   string `json:"frameId"`
		LoaderID  string `json:"loaderId"`
		ErrorText string `json:"errorText"`
	}
	if err := p.call(ctx, "Page.navigate", cdpParams{"url": targetURL}, &res); err != nil {
		return err
	}
	if res.ErrorText != "" {
		return fmt.Errorf("e2e: navigate %s: %s", targetURL, res.ErrorText)
	}
	if res.FrameID != "" {
		p.mu.Lock()
		p.frameID = res.FrameID
		p.mu.Unlock()
	}
	if res.LoaderID == "" {
		p.mu.Lock()
		p.loaded = prevLoaded
		p.mu.Unlock()
	}
	return p.waitReady(ctx)
}

func (p *cdpPage) Reload(ctx context.Context) error {
	p.mu.Lock()
	p.loaded = false
	p.mu.Unlock()
	if err := p.call(ctx, "Page.reload", nil, nil); err != nil {
		return err
	}
	return p.waitReady(ctx)
}

func (p *cdpPage) waitReady(ctx context.Context) error {
	for {
		var ready bool
		err := p.Evaluate(ctx, "document.readyState === 'complete'", &ready)
		if err == nil && ready {
			p.mu.Lock()
			loaded := p.loaded
			p.mu.Unlock()
			if loaded {
				// Let two animation frames settle for hydration/layout.
				_ = p.Evaluate(ctx, "new Promise(r => requestAnimationFrame(() => requestAnimationFrame(() => r(true))))", nil)
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("e2e: waiting for page load: %w", ctx.Err())
		case <-time.After(25 * time.Millisecond):
		}
	}
}

func (p *cdpPage) URL(ctx context.Context) (string, error) {
	var raw string
	if err := p.Evaluate(ctx, "window.location.href", &raw); err == nil && raw != "" {
		return raw, nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.currentURL, nil
}

func (p *cdpPage) Evaluate(ctx context.Context, expression string, out any) error {
	var resp struct {
		Result struct {
			Type        string          `json:"type"`
			Value       json.RawMessage `json:"value"`
			Description string          `json:"description"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text      string `json:"text"`
			Exception struct {
				Description string `json:"description"`
			} `json:"exception"`
		} `json:"exceptionDetails"`
	}
	if err := p.call(ctx, "Runtime.evaluate", cdpParams{
		"expression":    expression,
		"returnByValue": true,
		"awaitPromise":  true,
		"userGesture":   true,
	}, &resp); err != nil {
		return err
	}
	if resp.ExceptionDetails != nil {
		detail := resp.ExceptionDetails.Exception.Description
		if detail == "" {
			detail = resp.ExceptionDetails.Text
		}
		return fmt.Errorf("e2e: JS evaluation error: %s", detail)
	}
	if out != nil && len(resp.Result.Value) > 0 {
		if err := json.Unmarshal(resp.Result.Value, out); err != nil {
			return fmt.Errorf("e2e: unmarshal JS result: %w", err)
		}
	}
	return nil
}

var _ MouseMover = (*cdpPage)(nil)

func (p *cdpPage) ClickAt(ctx context.Context, x, y float64) error {
	for _, typ := range []string{"mouseMoved", "mousePressed", "mouseReleased"} {
		args := cdpParams{
			"type": typ,
			"x":    x,
			"y":    y,
		}
		if typ != "mouseMoved" {
			args["button"] = "left"
			args["clickCount"] = 1
		}
		if err := p.call(ctx, "Input.dispatchMouseEvent", args, nil); err != nil {
			return err
		}
	}
	return nil
}

func (p *cdpPage) MoveMouse(ctx context.Context, x, y float64) error {
	return p.call(ctx, "Input.dispatchMouseEvent", cdpParams{
		"type": "mouseMoved",
		"x":    x,
		"y":    y,
	}, nil)
}

func (p *cdpPage) MouseDown(ctx context.Context, x, y float64) error {
	return p.call(ctx, "Input.dispatchMouseEvent", cdpParams{
		"type":       "mousePressed",
		"x":          x,
		"y":          y,
		"button":     "left",
		"buttons":    1,
		"clickCount": 1,
	}, nil)
}

func (p *cdpPage) MouseUp(ctx context.Context, x, y float64) error {
	return p.call(ctx, "Input.dispatchMouseEvent", cdpParams{
		"type":       "mouseReleased",
		"x":          x,
		"y":          y,
		"button":     "left",
		"buttons":    0,
		"clickCount": 1,
	}, nil)
}

func (p *cdpPage) InsertText(ctx context.Context, text string) error {
	return p.call(ctx, "Input.insertText", cdpParams{"text": text}, nil)
}

func (p *cdpPage) PressKey(ctx context.Context, key string) error {
	for _, typ := range []string{"keyDown", "keyUp"} {
		args := cdpParams{
			"type": typ,
			"key":  key,
		}
		if key == "Enter" {
			args["code"] = "Enter"
			args["windowsVirtualKeyCode"] = 13
			args["nativeVirtualKeyCode"] = 13
			if typ == "keyDown" {
				args["text"] = "\r"
			}
		} else if key == "Escape" {
			args["code"] = "Escape"
			args["windowsVirtualKeyCode"] = 27
			args["nativeVirtualKeyCode"] = 27
		} else if key == "Tab" {
			args["code"] = "Tab"
			args["windowsVirtualKeyCode"] = 9
			args["nativeVirtualKeyCode"] = 9
		}
		if err := p.call(ctx, "Input.dispatchKeyEvent", args, nil); err != nil {
			return err
		}
	}
	return nil
}

func (p *cdpPage) GetCookies(ctx context.Context, urls []string) ([]Cookie, error) {
	args := cdpParams{}
	if len(urls) > 0 {
		args["urls"] = urls
	}
	var resp struct {
		Cookies []Cookie `json:"cookies"`
	}
	if err := p.call(ctx, "Network.getCookies", args, &resp); err != nil {
		return nil, err
	}
	return resp.Cookies, nil
}

func (p *cdpPage) SetCookie(ctx context.Context, cookie Cookie) error {
	args := cdpParams{
		"name":     cookie.Name,
		"value":    cookie.Value,
		"httpOnly": cookie.HTTPOnly,
		"secure":   cookie.Secure,
	}
	if cookie.URL != "" {
		args["url"] = cookie.URL
	}
	if cookie.Domain != "" {
		args["domain"] = cookie.Domain
	}
	if cookie.Path != "" {
		args["path"] = cookie.Path
	}
	var resp struct {
		Success bool `json:"success"`
	}
	if err := p.call(ctx, "Network.setCookie", args, &resp); err != nil {
		return err
	}
	if !resp.Success {
		return fmt.Errorf("e2e: Chrome rejected cookie %q", cookie.Name)
	}
	return nil
}

func (p *cdpPage) Screenshot(ctx context.Context) ([]byte, error) {
	var resp struct {
		Data string `json:"data"`
	}
	if err := p.call(ctx, "Page.captureScreenshot", cdpParams{
		"format":                "png",
		"captureBeyondViewport": false,
	}, &resp); err != nil {
		return nil, err
	}
	return base64.StdEncoding.DecodeString(resp.Data)
}

func (p *cdpPage) StartScreencast(ctx context.Context, fps int, onFrame func(ScreencastFrame)) error {
	p.mu.Lock()
	p.onFrame = onFrame
	p.recording = true
	p.mu.Unlock()

	return p.call(ctx, "Page.startScreencast", cdpParams{
		"format":        "jpeg",
		"quality":       90,
		"everyNthFrame": 1,
	}, nil)
}

func (p *cdpPage) StopScreencast(ctx context.Context) error {
	p.mu.Lock()
	wasRecording := p.recording
	p.recording = false
	p.onFrame = nil
	p.mu.Unlock()
	if !wasRecording {
		return nil
	}
	return p.call(ctx, "Page.stopScreencast", nil, nil)
}

func (p *cdpPage) Close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	p.recording = false
	p.onFrame = nil
	p.listeners = nil
	p.requestPaths = nil
	unsub := p.unsubCDP
	p.unsubCDP = nil
	p.mu.Unlock()

	if unsub != nil {
		unsub()
	}
	closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return p.conn.call(closeCtx, "", "Target.closeTarget", cdpParams{
		"targetId": p.targetID,
	}, nil)
}

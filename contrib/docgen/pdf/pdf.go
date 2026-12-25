// Package pdf prints HTML to PDF with headless Chrome or Chromium through
// github.com/chromedp/chromedp.
//
// A Renderer starts one browser on first use and prints each document in a
// new tab, so renders can run in parallel. The browser never fetches anything
// by default: the HTML is served to the tab from memory, scripts are
// disabled, and every other request (stylesheets, images, fonts, file:// and
// metadata URLs) is refused. Inline your CSS and embed images and fonts as
// data: URLs, or allow chosen URLs with Options.AllowURL. This keeps
// user-controlled values in the HTML from reading local files or reaching
// internal services.
package pdf

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/fetch"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

// ContentType is the media type of a PDF file.
const ContentType = "application/pdf"

// EnvChromePath names the environment variable that holds the browser binary
// when Config.ChromePath is empty.
const EnvChromePath = "CICADEL_CHROME_PATH"

// ErrNoChrome is returned when no Chrome or Chromium binary is configured or
// found.
var ErrNoChrome = errors.New("pdf: no Chrome or Chromium binary found; set " + EnvChromePath)

// documentURL is the address the HTML is served at inside the tab. It is
// plain HTTP so that allowed http:// assets are not blocked as mixed content.
// The .invalid top-level domain never resolves, and the request never leaves
// the browser because it is answered from memory.
const documentURL = "http://document.cicadel.invalid/"

// Config configures the browser.
type Config struct {
	// ChromePath is the browser binary. Empty means $CICADEL_CHROME_PATH,
	// then FindChrome.
	ChromePath string
	// NoSandbox starts Chrome with --no-sandbox, which Chrome requires when
	// it runs as root, as in many containers. Prefer a non-root user.
	NoSandbox bool
}

// Paper is a paper size in inches.
type Paper struct{ Width, Height float64 }

// Common paper sizes.
var (
	A4     = Paper{8.27, 11.69}
	A5     = Paper{5.83, 8.27}
	Letter = Paper{8.5, 11}
	Legal  = Paper{8.5, 14}
)

// Margins are page margins in inches.
type Margins struct{ Top, Right, Bottom, Left float64 }

// Options control one render.
type Options struct {
	Paper   Paper    // zero means A4
	Margins *Margins // nil means Chrome's default of 1cm on each side

	Landscape         bool
	PrintBackground   bool // print background colors and images
	PreferCSSPageSize bool // let a CSS @page size rule win over Paper

	// HeaderTemplate and FooterTemplate are HTML printed on each page. Chrome
	// fills elements with the classes date, title, url, pageNumber and
	// totalPages. Leave both empty for no header and footer.
	HeaderTemplate string
	FooterTemplate string

	// Timeout bounds the whole render. Zero means 30 seconds.
	Timeout time.Duration

	// JavaScript runs the page's scripts. Leave it off for templates that
	// contain user data.
	JavaScript bool

	// AllowURL reports whether the page may fetch url. Nil refuses every
	// request; data: URLs always work. Chrome itself still refuses loopback
	// and private-network addresses, so allowed assets must be public URLs.
	AllowURL func(url string) bool
}

// FindChrome returns the path of an installed Chrome or Chromium: the usual
// macOS application paths, then common binary names on PATH.
func FindChrome() (string, error) {
	var candidates []string
	if runtime.GOOS == "darwin" {
		candidates = append(candidates,
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Chromium.app/Contents/MacOS/Chromium",
		)
	}
	candidates = append(candidates,
		"chrome-headless-shell", "headless_shell", "headless-shell",
		"google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "chrome",
	)
	for _, c := range candidates {
		if p, err := exec.LookPath(c); err == nil {
			return p, nil
		}
	}
	return "", ErrNoChrome
}

// chromePath resolves the browser binary for cfg: cfg.ChromePath,
// $CICADEL_CHROME_PATH, then FindChrome.
func (cfg Config) chromePath() (string, error) {
	for _, p := range []string{cfg.ChromePath, os.Getenv(EnvChromePath)} {
		if p != "" {
			found, err := exec.LookPath(p)
			if err != nil {
				return "", fmt.Errorf("pdf: Chrome binary %q: %w", p, err)
			}
			return found, nil
		}
	}
	return FindChrome()
}

// Renderer prints HTML to PDF. It is safe for concurrent use. Call Close to
// stop the browser.
type Renderer struct {
	path      string
	noSandbox bool

	mu      sync.Mutex
	closed  bool
	browser context.Context
	cancel  context.CancelFunc
}

// New returns a Renderer for cfg. It resolves the browser binary at once,
// returning ErrNoChrome when there is none, and starts the browser on the
// first Render.
func New(cfg Config) (*Renderer, error) {
	path, err := cfg.chromePath()
	if err != nil {
		return nil, err
	}
	return &Renderer{path: path, noSandbox: cfg.NoSandbox}, nil
}

// Close stops the browser. Renders after Close fail.
func (r *Renderer) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	r.stopLocked()
	return nil
}

func (r *Renderer) stopLocked() {
	if r.cancel != nil {
		r.cancel()
		r.browser, r.cancel = nil, nil
	}
}

// browserContext returns the running browser, starting it if needed. restart
// replaces a browser that failed.
func (r *Renderer) browserContext(restart bool) (context.Context, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil, errors.New("pdf: renderer closed")
	}
	if restart || (r.browser != nil && r.browser.Err() != nil) {
		r.stopLocked()
	}
	if r.browser != nil {
		return r.browser, nil
	}
	opts := append(chromedp.DefaultExecAllocatorOptions[:], chromedp.ExecPath(r.path))
	if r.noSandbox {
		opts = append(opts, chromedp.NoSandbox)
	}
	allocCtx, cancelAlloc := chromedp.NewExecAllocator(context.Background(), opts...)
	browser, cancelBrowser := chromedp.NewContext(allocCtx)
	if err := chromedp.Do(browser); err != nil {
		cancelBrowser()
		cancelAlloc()
		return nil, fmt.Errorf("pdf: start Chrome: %w", err)
	}
	r.browser = browser
	r.cancel = func() { cancelBrowser(); cancelAlloc() }
	return browser, nil
}

// openTab opens a new tab, restarting the browser once if it has died.
func (r *Renderer) openTab() (context.Context, context.CancelFunc, error) {
	var err error
	for attempt := range 2 {
		var browser context.Context
		if browser, err = r.browserContext(attempt > 0); err != nil {
			return nil, nil, err
		}
		tab, cancel := chromedp.NewContext(browser)
		if err = chromedp.Do(tab); err == nil {
			return tab, cancel, nil
		}
		cancel()
	}
	return nil, nil, fmt.Errorf("pdf: open tab: %w", err)
}

// Render prints html with opts and returns the PDF. It stops when ctx is
// done or opts.Timeout passes.
func (r *Renderer) Render(ctx context.Context, html []byte, opts Options) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	tab, closeTab, err := r.openTab()
	if err != nil {
		return nil, err
	}
	defer closeTab()
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	// The tab must outlive the first Run, so limits apply to a child.
	tctx, cancel := context.WithTimeout(tab, timeout)
	defer cancel()
	defer context.AfterFunc(ctx, cancel)()

	// Subscribe before enabling interception so no request is missed.
	go serve(tctx, chromedp.Events(tctx, fetch.RequestPaused), html, opts.AllowURL)
	if _, err := chromedp.Call(tctx, fetch.Enable, fetch.EnableParams{
		Patterns: []*fetch.RequestPattern{{URLPattern: "*"}},
	}); err != nil {
		return nil, r.fail(ctx, err)
	}
	if !opts.JavaScript {
		if _, err := chromedp.Call(tctx, emulation.SetScriptExecutionDisabled,
			emulation.SetScriptExecutionDisabledParams{Value: true}); err != nil {
			return nil, r.fail(ctx, err)
		}
	}
	if err := chromedp.Do(tctx, chromedp.Navigate(documentURL)); err != nil {
		return nil, r.fail(ctx, err)
	}
	out, err := chromedp.Run(tctx, chromedp.PrintToPDF(opts.params))
	if err != nil {
		return nil, r.fail(ctx, err)
	}
	return out, nil
}

func (r *Renderer) fail(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	return fmt.Errorf("pdf: render: %w", err)
}

// serve answers the tab's requests: the document from memory, allowed URLs
// from the network, and nothing else.
func serve(ctx context.Context, events iter.Seq2[fetch.EventRequestPaused, error], html []byte, allow func(string) bool) {
	for ev, err := range events {
		if err != nil {
			return
		}
		url := ev.Request.URL
		switch {
		case url == documentURL:
			_, err = chromedp.Call(ctx, fetch.FulfillRequest, fetch.FulfillRequestParams{
				RequestID:    ev.RequestID,
				ResponseCode: 200,
				ResponseHeaders: []*fetch.HeaderEntry{
					{Name: "Content-Type", Value: "text/html; charset=utf-8"},
					{Name: "Cache-Control", Value: "no-store"},
				},
				Body: html,
			})
		case allow != nil && allow(url):
			_, err = chromedp.Call(ctx, fetch.ContinueRequest, fetch.ContinueRequestParams{RequestID: ev.RequestID})
		default:
			_, err = chromedp.Call(ctx, fetch.FailRequest, fetch.FailRequestParams{
				RequestID: ev.RequestID, ErrorReason: network.ErrorReasonBlockedByClient,
			})
		}
		if err != nil && ctx.Err() != nil {
			return
		}
	}
}

func (o Options) params(p *page.PrintToPDFParams) {
	paper := o.Paper
	if paper == (Paper{}) {
		paper = A4
	}
	p.PaperWidth, p.PaperHeight = paper.Width, paper.Height
	if m := o.Margins; m != nil {
		p.MarginTop, p.MarginRight, p.MarginBottom, p.MarginLeft = &m.Top, &m.Right, &m.Bottom, &m.Left
	}
	p.Landscape = &o.Landscape
	p.PrintBackground = &o.PrintBackground
	p.PreferCSSPageSize = &o.PreferCSSPageSize
	if o.HeaderTemplate != "" || o.FooterTemplate != "" {
		t := true
		p.DisplayHeaderFooter = &t
		// Chrome prints its own default when a template is empty.
		p.HeaderTemplate, p.FooterTemplate = or(o.HeaderTemplate, "<span></span>"), or(o.FooterTemplate, "<span></span>")
	}
}

func or(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

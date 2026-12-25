package devbrowser

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Step struct {
	Action   string `json:"action"`
	Selector string `json:"selector,omitempty"`
	Path     string `json:"path,omitempty"`
	Value    string `json:"value,omitempty"`
}

// Request is the control plane input. Password is supplied only by the local
// login CLI, never as an MCP argument. Do not log requests.
type Request struct {
	Path          string   `json:"path,omitempty"`
	Paths         []string `json:"paths,omitempty"`
	Viewport      string   `json:"viewport,omitempty"`
	DPR           float64  `json:"dpr,omitempty"`
	ColorScheme   string   `json:"color_scheme,omitempty"`
	Selector      string   `json:"selector,omitempty"`
	WaitSelector  string   `json:"wait_selector,omitempty"`
	FullPage      bool     `json:"full_page,omitempty"`
	AllowExternal bool     `json:"allow_external,omitempty"`
	As            string   `json:"as,omitempty"`
	Steps         []Step   `json:"steps,omitempty"`
	Screenshot    bool     `json:"screenshot,omitempty"`
	LoginEmail    string   `json:"login_email,omitempty"`
	Password      string   `json:"password,omitempty"`
	LoginPath     string   `json:"login_path,omitempty"`
}

type Size struct {
	Width  int `json:"width"`
	Height int `json:"height"`
}

type Form struct {
	Method  string `json:"method"`
	HasCSRF bool   `json:"has_csrf"`
}

type Summary struct {
	Landmarks []string `json:"landmarks"`
	Forms     []Form   `json:"forms"`
	Alerts    []string `json:"alerts"`
}

type StepResult struct {
	Action string `json:"action"`
	OK     bool   `json:"ok"`
	Error  string `json:"error,omitempty"`
}

// Report records one page and viewport. IDs is an internal correlation set
// for all same-origin responses, including asynchronous requests.
type Report struct {
	Path         string          `json:"path"`
	Status       int             `json:"http_status"`
	RequestID    string          `json:"request_id"`
	Viewport     Size            `json:"viewport"`
	Document     Size            `json:"document"`
	DPR          float64         `json:"dpr"`
	Overflow     bool            `json:"horizontal_overflow"`
	Stylesheets  int             `json:"stylesheets_loaded"`
	Broken       []string        `json:"broken_images"`
	Console      []string        `json:"console_errors"`
	Exceptions   []string        `json:"page_exceptions"`
	Failures     []string        `json:"network_failures"`
	ServerErrors []any           `json:"server_errors"`
	Summary      Summary         `json:"a11y_summary"`
	Snapshot     string          `json:"snapshot,omitempty"`
	Steps        []StepResult    `json:"steps,omitempty"`
	Issues       []string        `json:"issues"`
	IDs          map[string]bool `json:"-"`
}

type Result struct {
	Reports []Report `json:"reports"`
	PNG     []byte   `json:"png,omitempty"`
}

// Diagnostics is the JSON payload shared by the CLI and MCP text blocks.
func (r Result) Diagnostics(kind string) any {
	if kind != "check" && len(r.Reports) == 1 {
		return r.Reports[0]
	}
	return Result{Reports: r.Reports}
}

func viewport(s string) (Size, error) {
	switch s {
	case "desktop", "":
		return Size{1280, 800}, nil
	case "tablet":
		return Size{768, 1024}, nil
	case "mobile":
		return Size{390, 844}, nil
	}
	a, b, _ := strings.Cut(strings.ToLower(s), "x")
	w, e := strconv.Atoi(a)
	h, f := strconv.Atoi(b)
	if e != nil || f != nil || w < 1 || h < 1 || w > 4096 || h > 4096 {
		return Size{}, errors.New("expected desktop, tablet, mobile or WxH (1–4096)")
	}
	return Size{w, h}, nil
}

func (r Request) Validate(kind string) error {
	if r.As != "" && r.LoginEmail != "" || (r.Password == "") != (r.LoginEmail == "") || r.LoginPath != "" && r.LoginEmail == "" {
		return errors.New("choose --as or supply both login email and password")
	}
	if r.ColorScheme != "" && r.ColorScheme != "light" && r.ColorScheme != "dark" {
		return errors.New("expected light or dark color scheme")
	}
	if math.IsNaN(r.DPR) || r.DPR != 0 && (r.DPR < 0.5 || r.DPR > 3) {
		return errors.New("expected DPR between 0.5 and 3")
	}
	if r.FullPage && r.Selector != "" {
		return errors.New("choose full_page or selector")
	}
	if kind == "check" && r.Selector != "" || kind != "screenshot" && !r.Screenshot && r.FullPage {
		return errors.New("unsupported capture options")
	}
	if kind != "interact" && (len(r.Steps) > 0 || r.Screenshot) {
		return errors.New("steps and optional screenshot require interact")
	}
	paths := []string{r.Path}
	switch kind {
	case "check":
		paths = r.Paths
		if len(paths) == 0 || r.Path != "" {
			return errors.New("check requires paths")
		}
	case "interact":
		if len(r.Steps) < 1 || len(r.Steps) > 20 {
			return errors.New("interact requires 1–20 steps")
		}
		for _, s := range r.Steps {
			switch s.Action {
			case "navigate":
				paths = append(paths, s.Path)
			case "click", "select", "fill", "submit", "wait_selector":
				if s.Selector == "" {
					return errors.New("step requires selector")
				}
			case "wait_idle":
			default:
				return errors.New("unknown interaction action")
			}
		}
	case "screenshot", "snapshot":
	default:
		return errors.New("unknown browser operation")
	}
	views := strings.Split(r.Viewport, ",")
	if kind != "check" && (len(views) > 1 || len(r.Paths) > 0) || len(paths)*len(views) > 32 {
		return errors.New("only check accepts multiple paths and viewports (32 captures maximum)")
	}
	for _, v := range views {
		size, err := viewport(v)
		if err != nil {
			return err
		}
		if (kind == "screenshot" || r.Screenshot) && float64(size.Width*size.Height)*r.DPR*r.DPR > 32e6 {
			return errors.New("screenshot exceeds 32 megapixels")
		}
	}
	if r.LoginPath != "" {
		paths = append([]string{r.LoginPath}, paths...)
	}
	for _, path := range paths {
		if _, err := (policy{origin: "http://127.0.0.1"}).target(path); err != nil {
			return err
		}
	}
	return nil
}

// Pool owns one warm browser. Serial execution bounds resource usage and keeps
// cookies, CDP events and request correlation isolated between callers.
type Pool struct {
	Chrome   string
	mu       sync.Mutex
	client   *client
	timer    *time.Timer
	last     time.Time
	sessions map[[32]byte]http.Cookie
}

func (b *Pool) close() {
	if b.timer != nil {
		b.timer.Stop()
	}
	if b.client != nil {
		b.client.stop()
		b.client = nil
	}
}

func (b *Pool) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.close()
	b.sessions = nil
}

// Run uses a fresh context per capture. An explicit caller supplies the
// trusted origin, which can never be changed by browser tool arguments.
func (b *Pool) Run(ctx context.Context, origin, kind string, r Request, cookie *http.Cookie) (Result, error) {
	var res Result
	if !validOrigin(origin) {
		return res, errors.New("browser requires a loopback HTTP(S) origin")
	}
	if err := r.Validate(kind); err != nil {
		return res, err
	}
	if r.As != "" && cookie == nil {
		return res, errors.New("--as requires a running dev server with dev-session enabled")
	}
	if !b.mu.TryLock() {
		return res, errors.New("dev browser busy, retry after the active capture")
	}
	defer b.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	if b.client == nil {
		c, err := launch(ctx, b.Chrome, false)
		if err != nil {
			return res, err
		}
		b.client = c
	}
	if b.timer != nil {
		b.timer.Stop()
	}
	defer func() {
		b.last = time.Now()
		b.timer = time.AfterFunc(idleTimeout, func() {
			b.mu.Lock()
			defer b.mu.Unlock()
			if time.Since(b.last) >= idleTimeout {
				b.close()
			}
		})
	}()
	if r.DPR == 0 {
		r.DPR = 1
	}
	if r.ColorScheme == "" {
		r.ColorScheme = "light"
	}
	paths := r.Paths
	if kind != "check" {
		paths = []string{r.Path}
	}
	for _, path := range paths {
		for _, v := range strings.Split(r.Viewport, ",") {
			size, _ := viewport(v)
			pageCtx, stop := context.WithTimeout(ctx, 30*time.Second)
			p := &page{
				ctx: pageCtx, c: b.client, policy: policy{origin, r.AllowExternal}, pending: map[string]string{},
				report: Report{Viewport: size, DPR: r.DPR},
			}
			p.resetDiagnostics()
			png, err := b.capture(p, path, kind, r, cookie)
			stop()
			if err != nil {
				b.close()
				return Result{}, fmt.Errorf("browser %s: %w", kind, err)
			}
			p.report.audit()
			res.Reports = append(res.Reports, p.report)
			res.PNG = png
		}
	}
	return res, nil
}

func (r *Report) audit() {
	flag := func(b bool, s string) {
		if b {
			r.Issues = append(r.Issues, s)
		}
	}
	flag(r.Status >= 400 || r.Status == 0, "http_status")
	flag(len(r.Console) > 0, "console_errors")
	flag(len(r.Exceptions) > 0, "page_exceptions")
	flag(len(r.Failures) > 0, "network_failures")
	flag(len(r.Broken) > 0, "broken_images")
	flag(r.Overflow, "horizontal_overflow")
	for _, f := range r.Summary.Forms {
		if f.Method == "post" && !f.HasCSRF {
			flag(true, "missing_csrf")
			break
		}
	}
}

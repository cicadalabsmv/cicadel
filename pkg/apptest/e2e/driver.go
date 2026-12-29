package e2e

import (
	"context"
	"time"
)

// Cookie represents a browser cookie exposed by a Driver.
type Cookie struct {
	Name     string `json:"name"`
	Value    string `json:"value"`
	URL      string `json:"url,omitempty"`
	Domain   string `json:"domain,omitempty"`
	Path     string `json:"path,omitempty"`
	HTTPOnly bool   `json:"httpOnly,omitempty"`
	Secure   bool   `json:"secure,omitempty"`
}

// ScreencastFrame holds a single JPEG screencast frame with a monotonic timestamp.
type ScreencastFrame struct {
	Data      []byte
	Timestamp time.Time
	SessionID int
}

// PageEventKind identifies the kind of runtime event emitted by a BrowserPage.
type PageEventKind string

const (
	EventConsoleError   PageEventKind = "console_error"
	EventPageError      PageEventKind = "page_error"
	EventHTTPResponse   PageEventKind = "http_response"
	EventNetworkFailed  PageEventKind = "network_failed"
	EventFrameNavigated PageEventKind = "frame_navigated"
	EventLoadFired      PageEventKind = "load_fired"
)

// PageEvent carries diagnostic and lifecycle notifications from a BrowserPage.
// Path holds only a sanitized URL pathname (never query strings or credentials)
// when an associated resource URL is available.
type PageEvent struct {
	Kind         PageEventKind
	Message      string
	URL          string
	Path         string
	Status       int
	Headers      map[string]string
	ResourceType string
	IsMainFrame  bool
	ErrorText    string
	Canceled     bool
}

// ContextOptions configures a newly created isolated BrowserContext.
type ContextOptions struct {
	Viewport Viewport
	BaseURL  string
}

// Driver abstracts the underlying browser automation engine so alternative
// backends or test doubles can plug in cleanly.
type Driver interface {
	NewContext(ctx context.Context, opts ContextOptions) (BrowserContext, error)
	Close() error
}

// BrowserContext represents an isolated browser storage/cookie partition
// (isolated cookies, localStorage, and sessionStorage).
type BrowserContext interface {
	NewPage(ctx context.Context) (BrowserPage, error)
	Close() error
}

// BrowserPage represents a single browser tab/target inside a BrowserContext.
type BrowserPage interface {
	Navigate(ctx context.Context, targetURL string) error
	Reload(ctx context.Context) error
	URL(ctx context.Context) (string, error)
	SetViewport(ctx context.Context, vp Viewport) error
	Evaluate(ctx context.Context, expression string, out any) error
	ClickAt(ctx context.Context, x, y float64) error
	InsertText(ctx context.Context, text string) error
	PressKey(ctx context.Context, key string) error
	GetCookies(ctx context.Context, urls []string) ([]Cookie, error)
	SetCookie(ctx context.Context, cookie Cookie) error
	Screenshot(ctx context.Context) ([]byte, error)
	StartScreencast(ctx context.Context, fps int, onFrame func(ScreencastFrame)) error
	StopScreencast(ctx context.Context) error
	OnEvent(fn func(PageEvent)) (unsubscribe func())
	Close() error
}

// MouseMover is an optional capability interface implemented by BrowserPage
// backends that support smooth pointer movement and discrete press/release
// events for realistic hover states and cursor choreography during video
// recording. Drivers that do not implement MouseMover fall back to ClickAt.
type MouseMover interface {
	MoveMouse(ctx context.Context, x, y float64) error
	MouseDown(ctx context.Context, x, y float64) error
	MouseUp(ctx context.Context, x, y float64) error
}

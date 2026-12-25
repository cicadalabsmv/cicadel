package observability

import (
	"context"
	"fmt"
	"io"
	"log/slog"
)

// Logging configures one structured logger. Use NewLogging for named routing.
type Logging struct {
	Output      io.Writer
	Format      string
	Level       *slog.LevelVar
	AddSource   bool
	ReplaceAttr func([]string, slog.Attr) slog.Attr
}

func NewLogger(c Logging) (*slog.Logger, error) {
	if c.Output == nil {
		return nil, fmt.Errorf("logging output required")
	}
	options := &slog.HandlerOptions{AddSource: c.AddSource}
	if c.ReplaceAttr != nil {
		// redactingHandler already redacts attributes before passing them to next;
		// re-redact after c.ReplaceAttr so a custom hook cannot expose sensitive keys.
		options.ReplaceAttr = func(groups []string, a slog.Attr) slog.Attr {
			return redactAttr(c.ReplaceAttr(groups, a))
		}
	}
	if c.Level != nil {
		options.Level = c.Level
	}
	var handler slog.Handler
	switch c.Format {
	case "", "json":
		handler = slog.NewJSONHandler(c.Output, options)
	case "text":
		handler = slog.NewTextHandler(c.Output, options)
	default:
		return nil, fmt.Errorf("logging format must be json or text")
	}
	return slog.New(&redactingHandler{next: handler}), nil
}

// Logger adds request correlation to application events.
func Logger(ctx context.Context, base *slog.Logger) *slog.Logger {
	if base == nil {
		base = slog.Default()
	}
	if id := RequestID(ctx); id != "" {
		return base.With("request_id", id)
	}
	return base
}

type redactingHandler struct {
	next   slog.Handler
	attrs  []slog.Attr
	groups []string
}

func (h *redactingHandler) Enabled(ctx context.Context, l slog.Level) bool {
	return h.next.Enabled(ctx, l)
}
func (h *redactingHandler) Handle(ctx context.Context, r slog.Record) error {
	return h.next.Handle(ctx, redactRecord(withRecordAttrs(r, h.attrs, h.groups)))
}
func (h *redactingHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	copy := *h
	copy.attrs = append(append([]slog.Attr(nil), h.attrs...), groupAttrs(attrs, h.groups)...)
	return &copy
}
func (h *redactingHandler) WithGroup(group string) slog.Handler {
	if group == "" {
		return h
	}
	copy := *h
	copy.groups = append(append([]string(nil), h.groups...), group)
	return &copy
}

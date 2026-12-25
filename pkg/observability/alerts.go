package observability

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/mail"
)

// EmailHandler sends redacted error records to an explicitly configured recipient.
// Calls are synchronous and bounded; an interval suppresses alert storms. The
// caller supplies a transport and owns retries/queues. No mail is sent at setup.
type EmailHandler struct {
	state  *alertState
	attrs  []slog.Attr
	groups []string
}
type alertState struct {
	mu                sync.Mutex
	last              time.Time
	sender            mail.Sender
	from              string
	to                []string
	interval, timeout time.Duration
}

func NewEmailHandler(sender mail.Sender, from string, to []string, interval time.Duration) (*EmailHandler, error) {
	if sender.Transport == nil || interval < 0 {
		return nil, fmt.Errorf("email alerts require transport and nonnegative interval")
	}
	if err := (mail.Message{From: from, To: to, Subject: "Application error", Text: "Error"}).Validate(); err != nil {
		return nil, err
	}
	return &EmailHandler{state: &alertState{sender: sender, from: from, to: append([]string(nil), to...), interval: interval, timeout: 5 * time.Second}}, nil
}
func (h *EmailHandler) Enabled(_ context.Context, level slog.Level) bool {
	return level >= slog.LevelError
}
func (h *EmailHandler) Handle(ctx context.Context, r slog.Record) error {
	h.state.mu.Lock()
	if !h.state.last.IsZero() && time.Since(h.state.last) < h.state.interval {
		h.state.mu.Unlock()
		return nil
	}
	h.state.last = time.Now()
	h.state.mu.Unlock()
	var body bytes.Buffer
	formatter := slog.NewJSONHandler(&body, &slog.HandlerOptions{Level: slog.LevelDebug})
	r = redactRecord(withRecordAttrs(r, h.attrs, h.groups))
	if err := formatter.Handle(ctx, r); err != nil {
		return err
	}
	bounded, cancel := context.WithTimeout(ctx, h.state.timeout)
	defer cancel()
	// Reserve the interval even after failure, preventing a broken mail service
	// from adding a blocking delivery attempt to every failing HTTP request.
	return h.state.sender.Send(bounded, mail.Message{From: h.state.from, To: h.state.to, Subject: "Application error", Text: body.String()})
}
func (h *EmailHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	copy := *h
	copy.attrs = append(append([]slog.Attr(nil), h.attrs...), groupAttrs(attrs, h.groups)...)
	return &copy
}
func (h *EmailHandler) WithGroup(group string) slog.Handler {
	if group == "" {
		return h
	}
	copy := *h
	copy.groups = append(append([]string(nil), h.groups...), group)
	return &copy
}

// Package flash stores one-time messages in the user's session, such as
// "Saved" after a form redirect, and renders them with an accessible component.
package flash

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/cicadalabsmv/cicadel/pkg/security"
)

// Level classifies a message. Error and warning messages are announced
// immediately by assistive technology; the others politely.
type Level string

const (
	Info    Level = "info"
	Success Level = "success"
	Warning Level = "warning"
	Error   Level = "error"
)

const (
	// MaxMessages bounds pending messages per session; adding more fails.
	MaxMessages = 20
	// MaxBytes bounds one message's text.
	MaxBytes   = 1000
	sessionKey = "cicadel_flash"
)

// ErrNoSession reports a request that did not pass through session middleware
// (security.Sessions.LoadAndSave or the accounts browser middleware).
var ErrNoSession = errors.New("flash: no session in request context; wrap the route with session middleware")

// ErrNoStore reports a request without a message store: the route is not
// wrapped by Messages.Middleware.
var ErrNoStore = errors.New("flash: no message store in request context; wrap the route with Messages.Middleware")

// Message is one pending message. Text is plain text and is always escaped.
type Message struct {
	Level Level  `json:"level"`
	Text  string `json:"text"`
}

// Messages stores messages in sessions. It is safe for concurrent use.
type Messages struct{ sessions *security.Sessions }

// New stores messages in sessions.
func New(sessions *security.Sessions) *Messages { return &Messages{sessions: sessions} }

type contextKey struct{}

// Middleware loads the session around next (nesting safely inside or around other
// LoadAndSave middleware of the same Sessions) and makes m available to handlers
// and components through From. The standard project installs it for every route.
func (m *Messages) Middleware(next http.Handler) http.Handler {
	if m == nil || m.sessions == nil {
		panic("flash: Middleware requires a store created by New with sessions")
	}
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), contextKey{}, m)))
	})
	return m.sessions.LoadAndSave(inner)
}

// From returns the message store installed by Middleware. Without one it returns
// nil: adding to the nil store reports ErrNoStore, while Pop and Peek return no
// messages, so pages render the same in tests that omit the middleware.
//
//	err := flash.From(r.Context()).Success(r.Context(), "Note created")
func From(ctx context.Context) *Messages {
	m, _ := ctx.Value(contextKey{}).(*Messages)
	return m
}

// Add appends a message for the current session. It is shown on the next
// response that calls Pop, typically after a redirect.
func (m *Messages) Add(ctx context.Context, level Level, text string) (err error) {
	if m == nil {
		return ErrNoStore
	}
	switch level {
	case Info, Success, Warning, Error:
	default:
		return fmt.Errorf("flash: unknown level %q", level)
	}
	if text == "" || len(text) > MaxBytes || !utf8.ValidString(text) {
		return fmt.Errorf("flash: text must be valid UTF-8 of 1 to %d bytes", MaxBytes)
	}
	defer recoverSession(&err)
	pending, err := m.load(ctx, false)
	if err != nil {
		return err
	}
	if len(pending) >= MaxMessages {
		return fmt.Errorf("flash: at most %d pending messages", MaxMessages)
	}
	data, err := json.Marshal(append(pending, Message{Level: level, Text: text}))
	if err != nil {
		return err
	}
	m.sessions.Put(ctx, sessionKey, string(data))
	return nil
}

func (m *Messages) Info(ctx context.Context, text string) error    { return m.Add(ctx, Info, text) }
func (m *Messages) Success(ctx context.Context, text string) error { return m.Add(ctx, Success, text) }
func (m *Messages) Warning(ctx context.Context, text string) error { return m.Add(ctx, Warning, text) }
func (m *Messages) Error(ctx context.Context, text string) error   { return m.Add(ctx, Error, text) }

// Pop returns pending messages in the order added and removes them, so each is
// shown once. Call it while rendering the page that displays them.
func (m *Messages) Pop(ctx context.Context) (messages []Message, err error) {
	defer recoverSession(&err)
	return m.load(ctx, true)
}

// Peek returns pending messages without removing them.
func (m *Messages) Peek(ctx context.Context) (messages []Message, err error) {
	defer recoverSession(&err)
	return m.load(ctx, false)
}

func (m *Messages) load(ctx context.Context, remove bool) ([]Message, error) {
	if m == nil {
		return nil, nil
	}
	if m.sessions == nil {
		return nil, errors.New("flash: sessions are required")
	}
	var raw string
	if remove {
		raw = m.sessions.PopString(ctx, sessionKey)
	} else {
		raw = m.sessions.GetString(ctx, sessionKey)
	}
	if raw == "" {
		return nil, nil
	}
	var messages []Message
	if err := json.Unmarshal([]byte(raw), &messages); err != nil {
		// Corrupt state is dropped rather than shown or retried forever.
		m.sessions.Remove(ctx, sessionKey)
		return nil, fmt.Errorf("flash: discarded unreadable messages: %w", err)
	}
	return messages, nil
}

// recoverSession converts only the session library's missing-context panic;
// any other panic propagates.
func recoverSession(err *error) {
	if v := recover(); v != nil {
		if message, ok := v.(string); ok && strings.Contains(message, "no session data in context") {
			*err = ErrNoSession
			return
		}
		panic(v)
	}
}

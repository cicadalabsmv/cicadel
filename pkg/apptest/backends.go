package apptest

import (
	"slices"
	"testing"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/cache"
	"github.com/cicadalabsmv/cicadel/pkg/mail"
)

// MailBox wraps mail.Capture with focused test assertions.
type MailBox struct {
	*mail.Capture
}

// NewMail creates an isolated in-memory mail capture backend and a matching
// mail.Sender for injecting into applications under test.
func NewMail() (*MailBox, mail.Sender) {
	c := &mail.Capture{}
	return &MailBox{Capture: c}, mail.Sender{Transport: c}
}

// AssertCount fails the test if the captured message count does not equal want,
// and returns the captured messages.
func (m *MailBox) AssertCount(t testing.TB, want int) []mail.Message {
	t.Helper()
	msgs := m.Messages()
	if len(msgs) != want {
		t.Errorf("captured mail count = %d, want %d", len(msgs), want)
	}
	return msgs
}

// AssertLast returns the most recently captured message, failing immediately if
// no mail was sent.
func (m *MailBox) AssertLast(t testing.TB) mail.Message {
	t.Helper()
	msgs := m.Messages()
	if len(msgs) == 0 {
		t.Fatal("expected at least one captured email, got 0")
	}
	return msgs[len(msgs)-1]
}

// AssertSentTo returns the most recent message addressed to recipient (in To,
// Cc, or Bcc) and fails the test if none was sent.
func (m *MailBox) AssertSentTo(t testing.TB, recipient string) mail.Message {
	t.Helper()
	msgs := m.Messages()
	for i := len(msgs) - 1; i >= 0; i-- {
		msg := msgs[i]
		if slices.Contains(msg.To, recipient) || slices.Contains(msg.Cc, recipient) || slices.Contains(msg.Bcc, recipient) {
			return msg
		}
	}
	t.Fatalf("no captured email addressed to %q (captured %d messages)", recipient, len(msgs))
	return mail.Message{}
}

// NewCache returns an isolated, process-local *cache.Client backed by a fresh
// *cache.MemoryBackend for one test.
func NewCache(t testing.TB) *cache.Client {
	t.Helper()
	backend, err := cache.NewMemoryBackend(cicadel.DefaultCacheEntries, cicadel.DefaultCacheValueBytes)
	if err != nil {
		t.Fatalf("create test cache backend: %v", err)
	}
	reg, err := cache.NewRegistry(map[string]cache.Alias{
		"default": {Backend: backend, Namespace: "apptest", Version: "1"},
	})
	if err != nil {
		t.Fatalf("create test cache registry: %v", err)
	}
	client, err := reg.Lookup("default")
	if err != nil {
		t.Fatalf("resolve test cache client: %v", err)
	}
	return client
}

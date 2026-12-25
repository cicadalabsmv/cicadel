// Package mail composes template messages and delegates delivery to transports.
package mail

import (
	"bytes"
	"context"
	"fmt"
	"github.com/cicadalabsmv/cicadel/pkg/templates"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
	"mime"
	"net/mail"
	"strings"
	"sync"
	"text/template"
)

type Message struct {
	From                string
	To                  []string
	Subject, Text, HTML string
	Cc, Bcc, ReplyTo    []string
	Attachments         []Attachment
	// Headers accepts only X-* extension headers, Message-ID, In-Reply-To and References.
	Headers map[string]string
}

// Attachment owns immutable caller-provided bytes. MIME serialization base64-encodes them.
type Attachment struct {
	Filename, ContentType string
	Data                  []byte
}

type parsedMessage struct {
	msg        Message
	from       *mail.Address
	to         []*mail.Address
	cc         []*mail.Address
	bcc        []*mail.Address
	replyTo    []*mail.Address
	headerKeys []string
	hasID      bool
}

func parseAddressSlice(raw []string) ([]*mail.Address, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	out := make([]*mail.Address, len(raw))
	for i, a := range raw {
		if strings.ContainsAny(a, "\r\n\x00") {
			return nil, fmt.Errorf("invalid address")
		}
		parsed, err := mail.ParseAddress(a)
		if err != nil {
			return nil, fmt.Errorf("invalid address")
		}
		out[i] = parsed
	}
	return out, nil
}

func validateAndParse(m Message) (*parsedMessage, error) {
	if len(m.To)+len(m.Cc)+len(m.Bcc) == 0 {
		return nil, fmt.Errorf("recipient required")
	}
	if strings.ContainsAny(m.From, "\r\n\x00") {
		return nil, fmt.Errorf("invalid address")
	}
	from, err := mail.ParseAddress(m.From)
	if err != nil {
		return nil, fmt.Errorf("invalid address")
	}
	to, err := parseAddressSlice(m.To)
	if err != nil {
		return nil, err
	}
	cc, err := parseAddressSlice(m.Cc)
	if err != nil {
		return nil, err
	}
	bcc, err := parseAddressSlice(m.Bcc)
	if err != nil {
		return nil, err
	}
	replyTo, err := parseAddressSlice(m.ReplyTo)
	if err != nil {
		return nil, err
	}
	if strings.ContainsAny(m.Subject, "\r\n\x00") {
		return nil, fmt.Errorf("invalid subject")
	}
	if m.Text == "" && m.HTML == "" {
		return nil, fmt.Errorf("message body required")
	}
	var headerKeys []string
	hasID := false
	if len(m.Headers) > 0 {
		seen := make(map[string]bool, len(m.Headers))
		headerKeys = make([]string, 0, len(m.Headers))
		for key, value := range m.Headers {
			lower := strings.ToLower(key)
			if seen[lower] {
				return nil, fmt.Errorf("duplicate message header")
			}
			seen[lower] = true
			if !strings.HasPrefix(lower, "x-") && lower != "message-id" && lower != "in-reply-to" && lower != "references" {
				return nil, fmt.Errorf("unsupported message header")
			}
			if len(key) == 0 {
				return nil, fmt.Errorf("invalid header")
			}
			for _, c := range key {
				if c <= 32 || c >= 127 || c == ':' {
					return nil, fmt.Errorf("invalid header")
				}
			}
			if strings.ContainsAny(value, "\r\n\x00") {
				return nil, fmt.Errorf("invalid header")
			}
			if lower == "message-id" {
				hasID = true
			}
			headerKeys = append(headerKeys, key)
		}
	}
	for _, attachment := range m.Attachments {
		if attachment.Filename == "" || strings.ContainsAny(attachment.Filename, "\r\n\x00/\\") {
			return nil, fmt.Errorf("attachment requires a filename without path separators")
		}
		if attachment.ContentType != "" {
			if strings.ContainsAny(attachment.ContentType, "\r\n\x00") {
				return nil, fmt.Errorf("invalid attachment content type")
			}
			if _, _, err := mime.ParseMediaType(attachment.ContentType); err != nil {
				return nil, fmt.Errorf("invalid attachment content type")
			}
		}
	}
	return &parsedMessage{
		msg:        m,
		from:       from,
		to:         to,
		cc:         cc,
		bcc:        bcc,
		replyTo:    replyTo,
		headerKeys: headerKeys,
		hasID:      hasID,
	}, nil
}

func (m Message) Validate() error {
	_, err := validateAndParse(m)
	return err
}

type Transport interface {
	Send(context.Context, Message) error
}
type Sender struct{ Transport Transport }

func (s Sender) Send(ctx context.Context, m Message) error {
	if e := m.Validate(); e != nil {
		return e
	}
	if s.Transport == nil {
		return fmt.Errorf("mail transport required")
	}
	return s.Transport.Send(ctx, m)
}

// Render uses separate text and HTML template engines to preserve HTML escaping.
func Render(m Message, data any, text *template.Template, html *templates.Engine, htmlName string) (Message, error) {
	if text != nil {
		var b bytes.Buffer
		if e := text.Execute(&b, data); e != nil {
			return m, e
		}
		m.Text = b.String()
	}
	if html != nil {
		b, e := html.Render(htmlName, data)
		if e != nil {
			return m, e
		}
		m.HTML = string(b)
	}
	return m, m.Validate()
}

type Capture struct {
	mu       sync.Mutex
	messages []Message
}

func (c *Capture) Send(ctx context.Context, m Message) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	if e := m.Validate(); e != nil {
		return e
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	m = cloneMessage(m)
	c.messages = append(c.messages, m)
	return nil
}
func (c *Capture) Messages() []Message {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := append([]Message{}, c.messages...)
	for i := range out {
		out[i] = cloneMessage(out[i])
	}
	return out
}

// Reset clears captured messages.
func (c *Capture) Reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.messages = nil
}

func cloneMessage(m Message) Message {
	m.To = append([]string(nil), m.To...)
	m.Cc = append([]string(nil), m.Cc...)
	m.Bcc = append([]string(nil), m.Bcc...)
	m.ReplyTo = append([]string(nil), m.ReplyTo...)
	headers := make(map[string]string, len(m.Headers))
	for k, v := range m.Headers {
		headers[k] = v
	}
	m.Headers = headers
	m.Attachments = append([]Attachment(nil), m.Attachments...)
	for i := range m.Attachments {
		m.Attachments[i].Data = append([]byte(nil), m.Attachments[i].Data...)
	}
	return m
}

// SendMany stops at the first failure and returns the number accepted before it.
// A batch backend can reuse its connection; no automatic retry duplicates mail.
func (s Sender) SendMany(ctx context.Context, messages []Message) (int, error) {
	for _, m := range messages {
		if err := m.Validate(); err != nil {
			return 0, err
		}
	}
	if s.Transport == nil {
		return 0, fmt.Errorf("mail transport required")
	}
	if batch, ok := s.Transport.(interface {
		SendMany(context.Context, []Message) (int, error)
	}); ok {
		return batch.SendMany(ctx, messages)
	}
	for i, m := range messages {
		if err := s.Send(ctx, m); err != nil {
			return i, err
		}
	}
	return len(messages), nil
}

// RenderComponent renders trusted compiled UI content for an HTML email body.
// Text is supplied explicitly so clients can receive a plain-text alternative.
func RenderComponent(ctx context.Context, m Message, content ui.Content) (Message, error) {
	data, err := (ui.Renderer{}).Render(ctx, content)
	if err != nil {
		return m, err
	}
	m.HTML = string(data)
	return m, m.Validate()
}

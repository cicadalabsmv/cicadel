package mail

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	netmail "net/mail"
	"net/textproto"
	"sort"
	"time"
)

// Bytes validates and serializes an RFC 5322/MIME message. Bcc is envelope-only.
func (m Message) Bytes() ([]byte, error) {
	pm, err := validateAndParse(m)
	if err != nil {
		return nil, err
	}
	// Pre-size output buffer to avoid repeated doubling copies on large attachments.
	est := 512 + len(m.Subject) + len(m.Text) + len(m.HTML)
	for _, att := range m.Attachments {
		encLen := base64.StdEncoding.EncodedLen(len(att.Data))
		est += 256 + encLen + (encLen/76+2)*2
	}
	var out bytes.Buffer
	out.Grow(est)
	if err := writeParsedMessage(&out, pm); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func writeAddressList(out io.Writer, header string, addrs []*netmail.Address) error {
	if len(addrs) == 0 {
		return nil
	}
	if _, err := io.WriteString(out, header); err != nil {
		return err
	}
	if _, err := io.WriteString(out, ": "); err != nil {
		return err
	}
	for i, a := range addrs {
		if i > 0 {
			if _, err := io.WriteString(out, ", "); err != nil {
				return err
			}
		}
		if _, err := io.WriteString(out, a.String()); err != nil {
			return err
		}
	}
	_, err := io.WriteString(out, "\r\n")
	return err
}

func writeParsedMessage(out io.Writer, pm *parsedMessage) error {
	m := pm.msg
	if err := writeAddressList(out, "From", []*netmail.Address{pm.from}); err != nil {
		return err
	}
	if err := writeAddressList(out, "To", pm.to); err != nil {
		return err
	}
	if err := writeAddressList(out, "Cc", pm.cc); err != nil {
		return err
	}
	if err := writeAddressList(out, "Reply-To", pm.replyTo); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "Subject: %s\r\nDate: %s\r\nMIME-Version: 1.0\r\n", mime.QEncoding.Encode("utf-8", m.Subject), time.Now().UTC().Format(time.RFC1123Z)); err != nil {
		return err
	}
	if !pm.hasID {
		if _, err := fmt.Fprintf(out, "Message-ID: <%s@cicadel.local>\r\n", rand.Text()); err != nil {
			return err
		}
	}
	if len(pm.headerKeys) > 0 {
		keys := append([]string(nil), pm.headerKeys...)
		sort.Strings(keys)
		for _, key := range keys {
			if _, err := fmt.Fprintf(out, "%s: %s\r\n", textproto.CanonicalMIMEHeaderKey(key), mime.QEncoding.Encode("utf-8", m.Headers[key])); err != nil {
				return err
			}
		}
	}
	if len(m.Attachments) == 0 {
		return writeBody(out, m)
	}
	mixed := multipart.NewWriter(out)
	if _, err := fmt.Fprintf(out, "Content-Type: multipart/mixed; boundary=%q\r\n\r\n", mixed.Boundary()); err != nil {
		return err
	}
	if err := writeMixedBodyPart(mixed, m); err != nil {
		return err
	}
	for _, attachment := range m.Attachments {
		contentType := attachment.ContentType
		if contentType == "" {
			contentType = "application/octet-stream"
		}
		part, err := mixed.CreatePart(textproto.MIMEHeader{
			"Content-Type":              {contentType},
			"Content-Disposition":       {mime.FormatMediaType("attachment", map[string]string{"filename": attachment.Filename})},
			"Content-Transfer-Encoding": {"base64"},
		})
		if err != nil {
			return err
		}
		if err := writeBase64Wrapped(part, attachment.Data); err != nil {
			return err
		}
	}
	return mixed.Close()
}

func writeMixedBodyPart(mixed *multipart.Writer, m Message) error {
	if m.Text != "" && m.HTML != "" {
		// Create the nested multipart/alternative writer directly inside the
		// mixed part without buffering and string-splitting the body.
		probe := multipart.NewWriter(io.Discard)
		boundary := probe.Boundary()
		part, err := mixed.CreatePart(textproto.MIMEHeader{
			"Content-Type": {fmt.Sprintf("multipart/alternative; boundary=%q", boundary)},
		})
		if err != nil {
			return err
		}
		alt := multipart.NewWriter(part)
		if err := alt.SetBoundary(boundary); err != nil {
			return err
		}
		for _, body := range []struct{ kind, value string }{{"text/plain", m.Text}, {"text/html", m.HTML}} {
			sub, err := alt.CreatePart(textproto.MIMEHeader{
				"Content-Type":              {body.kind + "; charset=utf-8"},
				"Content-Transfer-Encoding": {"quoted-printable"},
			})
			if err != nil {
				return err
			}
			if err := writeQuoted(sub, body.value); err != nil {
				return err
			}
		}
		return alt.Close()
	}
	kind, value := "text/plain", m.Text
	if m.HTML != "" {
		kind, value = "text/html", m.HTML
	}
	part, err := mixed.CreatePart(textproto.MIMEHeader{
		"Content-Type":              {kind + "; charset=utf-8"},
		"Content-Transfer-Encoding": {"quoted-printable"},
	})
	if err != nil {
		return err
	}
	return writeQuoted(part, value)
}

// base64LineWrapper streams base64 output wrapped at 76-byte CRLF lines using
// a fixed stack buffer (zero per-line heap string allocations).
type base64LineWrapper struct {
	w   io.Writer
	col int
	buf [4096]byte
	n   int
}

func (lw *base64LineWrapper) flush() error {
	if lw.n == 0 {
		return nil
	}
	_, err := lw.w.Write(lw.buf[:lw.n])
	lw.n = 0
	return err
}

func (lw *base64LineWrapper) Write(p []byte) (int, error) {
	total := len(p)
	for len(p) > 0 {
		remLine := 76 - lw.col
		chunk := len(p)
		if chunk > remLine {
			chunk = remLine
		}
		if lw.n+chunk+2 > len(lw.buf) {
			if err := lw.flush(); err != nil {
				return total - len(p), err
			}
		}
		lw.n += copy(lw.buf[lw.n:], p[:chunk])
		p = p[chunk:]
		lw.col += chunk
		if lw.col == 76 {
			lw.buf[lw.n] = '\r'
			lw.buf[lw.n+1] = '\n'
			lw.n += 2
			lw.col = 0
		}
	}
	return total, nil
}

func writeBase64Wrapped(w io.Writer, data []byte) error {
	var lw base64LineWrapper
	lw.w = w
	enc := base64.NewEncoder(base64.StdEncoding, &lw)
	if _, err := enc.Write(data); err != nil {
		return err
	}
	if err := enc.Close(); err != nil {
		return err
	}
	if lw.col > 0 || len(data) == 0 {
		if lw.n+2 > len(lw.buf) {
			if err := lw.flush(); err != nil {
				return err
			}
		}
		lw.buf[lw.n] = '\r'
		lw.buf[lw.n+1] = '\n'
		lw.n += 2
	}
	return lw.flush()
}

func writeBody(out io.Writer, m Message) error {
	if m.Text != "" && m.HTML != "" {
		alternative := multipart.NewWriter(out)
		if _, err := fmt.Fprintf(out, "Content-Type: multipart/alternative; boundary=%q\r\n\r\n", alternative.Boundary()); err != nil {
			return err
		}
		for _, body := range []struct{ kind, value string }{{"text/plain", m.Text}, {"text/html", m.HTML}} {
			part, err := alternative.CreatePart(textproto.MIMEHeader{"Content-Type": {body.kind + "; charset=utf-8"}, "Content-Transfer-Encoding": {"quoted-printable"}})
			if err != nil {
				return err
			}
			if err := writeQuoted(part, body.value); err != nil {
				return err
			}
		}
		return alternative.Close()
	}
	kind, value := "text/plain", m.Text
	if m.HTML != "" {
		kind, value = "text/html", m.HTML
	}
	if _, err := fmt.Fprintf(out, "Content-Type: %s; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n", kind); err != nil {
		return err
	}
	return writeQuoted(out, value)
}
func writeQuoted(out io.Writer, value string) error {
	writer := quotedprintable.NewWriter(out)
	if _, err := io.WriteString(writer, value); err != nil {
		return err
	}
	return writer.Close()
}

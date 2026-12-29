package e2e

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const maxCDPMessageBytes = 64 << 20

type cdpParams = map[string]any

type cdpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type cdpMessage struct {
	ID        int             `json:"id,omitempty"`
	SessionID string          `json:"sessionId,omitempty"`
	Method    string          `json:"method,omitempty"`
	Params    json.RawMessage `json:"params,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
	Error     *cdpError       `json:"error,omitempty"`
}

type cdpTransport interface {
	read() ([]byte, error)
	write([]byte) error
	close() error
}

// pipeTransport speaks Chrome's null-delimited --remote-debugging-pipe protocol.
type pipeTransport struct {
	scanner *bufio.Scanner
	in      *os.File
	out     *os.File
	writeMu sync.Mutex
}

func newPipeTransport(in, out *os.File) *pipeTransport {
	s := bufio.NewScanner(in)
	s.Buffer(make([]byte, 0, 64<<10), maxCDPMessageBytes)
	s.Split(func(data []byte, eof bool) (int, []byte, error) {
		if i := bytes.IndexByte(data, 0); i >= 0 {
			return i + 1, data[:i], nil
		}
		if eof && len(data) > 0 {
			return 0, nil, io.ErrUnexpectedEOF
		}
		return 0, nil, nil
	})
	return &pipeTransport{scanner: s, in: in, out: out}
}

func (p *pipeTransport) read() ([]byte, error) {
	if p.scanner.Scan() {
		return p.scanner.Bytes(), nil
	}
	if err := p.scanner.Err(); err != nil {
		return nil, err
	}
	return nil, io.EOF
}

func (p *pipeTransport) write(data []byte) error {
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	buf := make([]byte, len(data)+1)
	copy(buf, data)
	buf[len(data)] = 0
	_, err := p.out.Write(buf)
	return err
}

func (p *pipeTransport) close() error {
	return errors.Join(p.in.Close(), p.out.Close())
}

// wsTransport speaks RFC 6455 WebSocket to Chrome's loopback DevToolsActivePort
// (used on Windows where ExtraFiles pipe inheritance is unavailable).
type wsTransport struct {
	conn    net.Conn
	r       *bufio.Reader
	writeMu sync.Mutex
}

func connectChromeWS(ctx context.Context, profileDir string) (*wsTransport, error) {
	waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for {
		raw, _ := os.ReadFile(filepath.Join(profileDir, "DevToolsActivePort"))
		lines := strings.Fields(string(raw))
		if len(lines) >= 2 && strings.HasPrefix(lines[1], "/devtools/browser/") {
			port, err := strconv.ParseUint(lines[0], 10, 16)
			if err != nil {
				return nil, err
			}
			addr := fmt.Sprintf("127.0.0.1:%d", port)
			conn, err := (&net.Dialer{}).DialContext(waitCtx, "tcp", addr)
			if err != nil {
				return nil, err
			}
			if deadline, ok := waitCtx.Deadline(); ok {
				_ = conn.SetDeadline(deadline)
			}
			w := &wsTransport{conn: conn, r: bufio.NewReader(conn)}
			var nonce [16]byte
			_, _ = rand.Read(nonce[:])
			key := base64.StdEncoding.EncodeToString(nonce[:])
			_, err = fmt.Fprintf(conn,
				"GET %s HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: %s\r\n\r\n",
				lines[1], addr, key,
			)
			if err != nil {
				_ = conn.Close()
				return nil, err
			}
			res, err := http.ReadResponse(w.r, nil)
			accept := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
			if err != nil ||
				res.StatusCode != http.StatusSwitchingProtocols ||
				!strings.EqualFold(res.Header.Get("Upgrade"), "websocket") ||
				!strings.EqualFold(res.Header.Get("Connection"), "upgrade") ||
				res.Header.Get("Sec-WebSocket-Accept") != base64.StdEncoding.EncodeToString(accept[:]) {
				_ = conn.Close()
				return nil, errors.New("e2e: Chrome WebSocket handshake failed")
			}
			_ = conn.SetDeadline(time.Time{})
			return w, nil
		}
		select {
		case <-waitCtx.Done():
			return nil, fmt.Errorf("e2e: waiting for Chrome DevToolsActivePort: %w", waitCtx.Err())
		case <-time.After(25 * time.Millisecond):
		}
	}
}

func (w *wsTransport) close() error { return w.conn.Close() }

func (w *wsTransport) write(data []byte) error { return w.writeFrame(1, data) }

func (w *wsTransport) writeFrame(op byte, data []byte) error {
	w.writeMu.Lock()
	defer w.writeMu.Unlock()
	b := []byte{128 | op}
	switch n := len(data); {
	case n < 126:
		b = append(b, 128|byte(n))
	case n <= 65535:
		b = binary.BigEndian.AppendUint16(append(b, 254), uint16(n))
	default:
		b = binary.BigEndian.AppendUint64(append(b, 255), uint64(n))
	}
	var mask [4]byte
	_, _ = rand.Read(mask[:])
	b = append(b, mask[:]...)
	for i, v := range data {
		b = append(b, v^mask[i%4])
	}
	_, err := w.conn.Write(b)
	return err
}

func (w *wsTransport) read() ([]byte, error) {
	var data []byte
	start := true
	for {
		var h [2]byte
		if _, err := io.ReadFull(w.r, h[:]); err != nil {
			return nil, err
		}
		op, fin := h[0]&15, h[0]&128 != 0
		n := uint64(h[1])
		invalid := errors.New("e2e: invalid Chrome WebSocket frame")
		if h[0]&112 != 0 || n > 127 || (op >= 8 && (!fin || n > 125)) {
			return nil, invalid
		}
		switch n {
		case 126:
			var v uint16
			if err := binary.Read(w.r, binary.BigEndian, &v); err != nil {
				return nil, err
			}
			n = uint64(v)
		case 127:
			if err := binary.Read(w.r, binary.BigEndian, &n); err != nil {
				return nil, err
			}
		}
		if n > maxCDPMessageBytes-uint64(len(data)) {
			return nil, invalid
		}
		part := make([]byte, n)
		if _, err := io.ReadFull(w.r, part); err != nil {
			return nil, err
		}
		switch op {
		case 8:
			return nil, io.EOF
		case 9:
			if err := w.writeFrame(10, part); err != nil {
				return nil, err
			}
			continue
		case 10:
			continue
		case 0, 1:
			if (op == 1) != start {
				return nil, invalid
			}
		default:
			return nil, invalid
		}
		data = append(data, part...)
		start = false
		if fin {
			return data, nil
		}
	}
}

// cdpConn multiplexes concurrent CDP command calls and session-scoped event
// listeners over a single Chrome transport.
type cdpConn struct {
	transport cdpTransport
	nextID    atomic.Int64

	mu        sync.Mutex
	closed    bool
	pending   map[int]chan cdpMessage
	listeners map[string]map[int]func(cdpMessage)
	nextSub   int
}

func newCDPConn(tr cdpTransport) *cdpConn {
	c := &cdpConn{
		transport: tr,
		pending:   make(map[int]chan cdpMessage),
		listeners: make(map[string]map[int]func(cdpMessage)),
	}
	go c.readLoop()
	return c
}

func (c *cdpConn) readLoop() {
	for {
		raw, err := c.transport.read()
		if err != nil {
			c.failAllPending()
			return
		}
		var msg cdpMessage
		if err := json.Unmarshal(raw, &msg); err != nil {
			continue
		}
		if msg.ID != 0 {
			c.mu.Lock()
			ch, ok := c.pending[msg.ID]
			if ok {
				delete(c.pending, msg.ID)
			}
			c.mu.Unlock()
			if ok {
				ch <- msg
			}
			continue
		}
		if msg.Method != "" {
			c.mu.Lock()
			subs := c.listeners[msg.SessionID]
			callbacks := make([]func(cdpMessage), 0, len(subs))
			for _, fn := range subs {
				callbacks = append(callbacks, fn)
			}
			c.mu.Unlock()
			for _, fn := range callbacks {
				fn(msg)
			}
		}
	}
}

func (c *cdpConn) failAllPending() {
	c.mu.Lock()
	c.closed = true
	pending := c.pending
	c.pending = make(map[int]chan cdpMessage)
	c.mu.Unlock()
	for _, ch := range pending {
		close(ch)
	}
}

func (c *cdpConn) subscribe(sessionID string, fn func(cdpMessage)) func() {
	c.mu.Lock()
	c.nextSub++
	subID := c.nextSub
	if c.listeners[sessionID] == nil {
		c.listeners[sessionID] = make(map[int]func(cdpMessage))
	}
	c.listeners[sessionID][subID] = fn
	c.mu.Unlock()

	return func() {
		c.mu.Lock()
		if subs := c.listeners[sessionID]; subs != nil {
			delete(subs, subID)
			if len(subs) == 0 {
				delete(c.listeners, sessionID)
			}
		}
		c.mu.Unlock()
	}
}

func (c *cdpConn) call(ctx context.Context, sessionID, method string, args cdpParams, out any) error {
	id := int(c.nextID.Add(1))
	if args == nil {
		args = cdpParams{}
	}
	req := cdpParams{
		"id":     id,
		"method": method,
		"params": args,
	}
	if sessionID != "" {
		req["sessionId"] = sessionID
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return err
	}

	ch := make(chan cdpMessage, 1)
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return errors.New("e2e: CDP connection is closed")
	}
	c.pending[id] = ch
	c.mu.Unlock()

	if err := c.transport.write(payload); err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return fmt.Errorf("e2e: send %s: %w", method, err)
	}

	select {
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return fmt.Errorf("e2e: %s: %w", method, ctx.Err())
	case msg, ok := <-ch:
		if !ok {
			return fmt.Errorf("e2e: %s: Chrome closed debugging transport", method)
		}
		if msg.Error != nil {
			return fmt.Errorf("e2e: %s: %s", method, msg.Error.Message)
		}
		if out != nil && len(msg.Result) > 0 {
			if err := json.Unmarshal(msg.Result, out); err != nil {
				return fmt.Errorf("e2e: decode %s response: %w", method, err)
			}
		}
		return nil
	}
}

func (c *cdpConn) close() error {
	c.failAllPending()
	return c.transport.close()
}

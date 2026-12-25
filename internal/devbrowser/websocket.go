package devbrowser

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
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
	"time"
)

// Windows cannot inherit ExtraFiles. Chrome writes the random port and
// browser endpoint into our private profile. Never dial a supplied host.
type websocket struct {
	net.Conn
	r  *bufio.Reader
	mu sync.Mutex
}

func connectWS(ctx context.Context, dir string) (*websocket, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for {
		b, _ := os.ReadFile(filepath.Join(dir, "DevToolsActivePort"))
		lines := strings.Fields(string(b))
		if len(lines) == 2 && strings.HasPrefix(lines[1], "/devtools/browser/") {
			port, err := strconv.ParseUint(lines[0], 10, 16)
			if err != nil {
				return nil, err
			}
			addr := fmt.Sprintf("127.0.0.1:%d", port)
			conn, err := new(net.Dialer).DialContext(ctx, "tcp", addr)
			if err != nil {
				return nil, err
			}
			deadline, _ := ctx.Deadline()
			conn.SetDeadline(deadline)
			w := &websocket{Conn: conn, r: bufio.NewReader(conn)}
			var nonce [16]byte
			rand.Read(nonce[:])
			key := base64.StdEncoding.EncodeToString(nonce[:])
			fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: %s\r\n\r\n", lines[1], addr, key)
			res, err := http.ReadResponse(w.r, nil)
			accept := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
			if err != nil || res.StatusCode != 101 || !strings.EqualFold(res.Header.Get("Upgrade"), "websocket") || !strings.EqualFold(res.Header.Get("Connection"), "upgrade") || res.Header.Get("Sec-WebSocket-Accept") != base64.StdEncoding.EncodeToString(accept[:]) {
				conn.Close()
				return nil, errors.New("Chrome WebSocket handshake failed")
			}
			conn.SetDeadline(time.Time{})
			return w, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
}

func (w *websocket) close()                  { w.Close() }
func (w *websocket) write(data []byte) error { return w.frame(1, data) }
func (w *websocket) frame(op byte, data []byte) error {
	w.mu.Lock()
	defer w.mu.Unlock()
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
	rand.Read(mask[:])
	b = append(b, mask[:]...)
	for i, v := range data {
		b = append(b, v^mask[i%4])
	}
	_, err := w.Write(b)
	return err
}

func (w *websocket) read() ([]byte, error) {
	var data []byte
	start := true
	for {
		var h [2]byte
		if _, err := io.ReadFull(w.r, h[:]); err != nil {
			return nil, err
		}
		op, fin := h[0]&15, h[0]&128 != 0
		n := uint64(h[1])
		invalid := errors.New("invalid Chrome WebSocket frame")
		if h[0]&112 != 0 || n > 127 || op >= 8 && (!fin || n > 125) {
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
		if n > maxMessage-uint64(len(data)) {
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
			if err := w.frame(10, part); err != nil {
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

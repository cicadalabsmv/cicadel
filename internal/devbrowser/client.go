// Package devbrowser drives isolated, short-lived pages in a local Chrome process.
// Only development tooling imports this package.
package devbrowser

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"time"
)

type params = map[string]any
type transport interface {
	read() ([]byte, error)
	write([]byte) error
	close()
}

const maxMessage = 64 << 20

type pipe struct {
	*bufio.Scanner
	in, out *os.File
}

func newPipe(in, out *os.File) *pipe {
	s := bufio.NewScanner(in)
	s.Buffer(nil, maxMessage)
	s.Split(func(data []byte, eof bool) (int, []byte, error) {
		if i := bytes.IndexByte(data, 0); i >= 0 {
			return i + 1, data[:i], nil
		}
		if eof && len(data) > 0 {
			return 0, nil, io.ErrUnexpectedEOF
		}
		return 0, nil, nil
	})
	return &pipe{s, in, out}
}

func (p *pipe) read() ([]byte, error) {
	if p.Scan() {
		return p.Bytes(), nil
	}
	if err := p.Err(); err != nil {
		return nil, err
	}
	return nil, io.EOF
}

func (p *pipe) write(data []byte) error { _, err := p.out.Write(append(data, 0)); return err }
func (p *pipe) close()                  { p.in.Close(); p.out.Close() }

type message struct {
	ID                int
	SessionID, Method string
	Params, Result    json.RawMessage
	Error             *struct{ Message string }
}

// Commands are serialized by Pool. The reader keeps draining the pipe even
// while a command awaits an event (notably Fetch during Page.navigate).
type client struct {
	transport
	next     int
	incoming chan message
	done     chan struct{}
	cmd      *exec.Cmd
	profile  string
}

func launch(ctx context.Context, path string, ws bool) (*client, error) {
	path, err := FindChrome(path)
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "cicadel-browser-*")
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(path, "--headless", "--user-data-dir="+dir, "--no-first-run",
		"--disable-background-networking", "--disable-extensions", "--disable-sync",
		"--no-default-browser-check", "--disable-quic", "--disable-dev-shm-usage",
		"--force-webrtc-ip-handling-policy=disable_non_proxied_udp",
		"--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1",
		"--disable-features=MediaRouter,OptimizationHints")
	c := &client{cmd: cmd, profile: dir, incoming: make(chan message, 32), done: make(chan struct{})}
	if ws || runtime.GOOS == "windows" {
		cmd.Args = append(cmd.Args, "--remote-debugging-address=127.0.0.1", "--remote-debugging-port=0", "about:blank")
		if err = cmd.Start(); err == nil {
			var conn *websocket
			conn, err = connectWS(ctx, dir)
			if err == nil {
				c.transport = conn
			}
		}
	} else {
		var rx, tx, childIn, childOut *os.File
		childIn, tx, err = os.Pipe()
		if err == nil {
			defer childIn.Close()
			rx, childOut, err = os.Pipe()
			if err != nil {
				tx.Close()
			} else {
				defer childOut.Close()
				c.transport = newPipe(rx, tx)
				cmd.Args = append(cmd.Args, "--remote-debugging-pipe", "about:blank")
				cmd.ExtraFiles = []*os.File{childIn, childOut}
				err = cmd.Start()
			}
		}
	}
	if err != nil {
		c.stop()
		return nil, err
	}
	go c.receive()
	return c, nil
}

func (c *client) stop() {
	close(c.done)
	if c.transport != nil {
		c.close()
	}
	if c.cmd.Process != nil {
		c.cmd.Process.Kill()
		c.cmd.Wait()
	}
	os.RemoveAll(c.profile)
}

func (c *client) receive() {
	defer close(c.incoming)
	for {
		data, err := c.read()
		var msg message
		if err != nil || json.Unmarshal(data, &msg) != nil {
			return
		}
		select {
		case c.incoming <- msg:
		case <-c.done:
			return
		}
	}
}

func (c *client) send(session, method string, args params) error {
	c.next++
	if args == nil {
		args = params{}
	}
	req := params{"method": method, "params": args, "id": c.next}
	if session != "" {
		req["sessionId"] = session
	}
	data, err := json.Marshal(req)
	if err != nil {
		return err
	}
	return c.write(data)
}

func (c *client) call(ctx context.Context, p *page, method string, args params, out any) error {
	session := ""
	if p != nil {
		session = p.session
	}
	if err := c.send(session, method, args); err != nil {
		return err
	}
	id := c.next
	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s: %w", method, ctx.Err())
		case msg, ok := <-c.incoming:
			if !ok {
				return errors.New("Chrome closed the debugging transport")
			}
			if msg.ID == id {
				if msg.Error != nil {
					return fmt.Errorf("%s: %s", method, msg.Error.Message)
				}
				if out != nil {
					return json.Unmarshal(msg.Result, out)
				}
				return nil
			}
			if p != nil && msg.SessionID == session && msg.Method != "" {
				if err := p.event(msg); err != nil {
					return err
				}
			}
		}
	}
}

const idleTimeout = 5 * time.Minute

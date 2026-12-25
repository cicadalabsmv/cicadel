package devserver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"sync"
	"time"
)

// Keep only the last part of compiler/startup output for browser diagnostics.
type capture struct {
	mu     sync.Mutex
	data   []byte
	closed bool
}

func (c *capture) Write(b []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.closed {
		const limit = 32 << 10
		c.data = append(c.data, b[max(0, len(b)-limit):]...)
		c.data = c.data[max(0, len(c.data)-limit):]
	}
	return len(b), nil
}

func (c *capture) finish() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	s := string(c.data)
	c.data = nil
	return s
}

type child struct {
	cmd  *exec.Cmd
	addr string
	done chan struct{}
	err  error // published by closing done
}

func (c *child) wait() {
	c.err = c.cmd.Wait()
	if out, ok := c.cmd.Stdout.(*logWriter); ok {
		out.finish()
	}
	close(c.done)
}

func start(ctx context.Context, binary, dir string, out io.Writer, timeout time.Duration) (*child, error) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	addr := l.Addr().String()
	if err = l.Close(); err != nil {
		return nil, err
	}
	cmd := exec.Command(binary, "runserver")
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "CICADEL_ADDRESS="+addr)
	cmd.Stdout = out
	cmd.Stderr = out
	cmd.Stdin = os.Stdin
	cmd.WaitDelay = timeout
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	c := &child{cmd: cmd, addr: addr, done: make(chan struct{})}
	go c.wait()
	probe, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	tick := time.NewTicker(15 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-c.done:
			return nil, c.exitError()
		case <-probe.Done():
			return nil, errors.Join(fmt.Errorf("waiting for runserver at %s: %w", addr, probe.Err()), c.stop(timeout))
		case <-tick.C:
			conn, err := (&net.Dialer{Timeout: 100 * time.Millisecond}).DialContext(probe, "tcp", addr)
			if err == nil {
				conn.Close()
				return c, nil
			}
		}
	}
}

func (c *child) exitError() error {
	if c.err != nil {
		return fmt.Errorf("runserver exited: %w", c.err)
	}
	return errors.New("runserver exited unexpectedly")
}

func (c *child) stop(timeout time.Duration) error {
	select {
	case <-c.done:
		return nil
	default:
	}
	// Processes without interrupt support go straight to forced shutdown.
	if err := c.cmd.Process.Signal(os.Interrupt); err == nil {
		select {
		case <-c.done:
			return nil
		case <-time.After(timeout):
		}
	}
	if err := c.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return err
	}
	<-c.done
	return nil
}

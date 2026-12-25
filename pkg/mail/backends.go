package mail

import (
	"context"
	"fmt"
	"io"
	"os"
	"sync"
)

// Console writes serialized messages to an explicit writer. Use only for local
// development: output contains private message bodies and recovery links.
type Console struct {
	Writer io.Writer
	mu     sync.Mutex
}

func (c *Console) Send(ctx context.Context, m Message) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.Writer == nil {
		return fmt.Errorf("console writer required")
	}
	data, err := m.Bytes()
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	_, err = c.Writer.Write(data)
	return err
}

// File writes each message to a new mode-0600 file in a private directory.
type File struct{ Directory string }

func (f File) Send(ctx context.Context, m Message) (err error) {
	if err = ctx.Err(); err != nil {
		return err
	}
	if f.Directory == "" {
		return fmt.Errorf("mail directory required")
	}
	data, err := m.Bytes()
	if err != nil {
		return err
	}
	if err = os.MkdirAll(f.Directory, 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(f.Directory, "message-*.eml")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(file.Name())
		}
	}()
	if _, err = file.Write(data); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}

// Discard validates a message without delivery, for explicit disabled-mail setups.
type Discard struct{}

func (Discard) Send(ctx context.Context, m Message) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return m.Validate()
}

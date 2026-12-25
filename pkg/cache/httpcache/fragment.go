package httpcache

import (
	"context"
	"errors"
	"io"
	"sync"
	"time"

	"github.com/a-h/templ"
	"github.com/cicadalabsmv/cicadel/pkg/cache"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
)

type fragmentFlightKey struct {
	client *cache.Client
	key    string
}

type fragmentCall struct {
	done chan struct{}
	data []byte
	err  error
}

var (
	fragmentFlightMu    sync.Mutex
	fragmentFlightCalls = map[fragmentFlightKey]*fragmentCall{}
)

func rawHTMLBytes(b []byte) ui.Content {
	return ui.Fragment(templ.ComponentFunc(func(_ context.Context, w io.Writer) error {
		_, err := w.Write(b)
		return err
	}))
}

// Fragment returns a cached server-rendered UI fragment for key, or renders it
// via render, buffers it through ui.Renderer, stores the rendered HTML bytes in
// client for ttl, and returns it as ui.Content. Concurrent misses for the same
// client and key are coalesced so only one render runs at a time.
//
// Callers must include every authorization, tenant, locale, and template
// variation in key. Only server-rendered ui.Content bytes produced by render
// are ever passed to rawHTMLBytes.
func Fragment(
	ctx context.Context,
	client *cache.Client,
	key string,
	ttl time.Duration,
	render func(context.Context) (ui.Content, error),
) (ui.Content, error) {
	if client == nil {
		return ui.Content{}, errors.New("httpcache: nil cache client")
	}
	if ttl <= 0 {
		return ui.Content{}, cache.ErrInvalidTTL
	}
	if render == nil {
		return ui.Content{}, errors.New("httpcache: nil render function")
	}
	if err := ctx.Err(); err != nil {
		return ui.Content{}, err
	}

	cached, ok, err := client.Get(ctx, key)
	if err != nil {
		return ui.Content{}, err
	}
	if ok {
		return rawHTMLBytes(cached), nil
	}

	fk := fragmentFlightKey{client: client, key: key}
	fragmentFlightMu.Lock()
	if existing, waiting := fragmentFlightCalls[fk]; waiting {
		fragmentFlightMu.Unlock()
		select {
		case <-existing.done:
			if existing.err != nil {
				return ui.Content{}, existing.err
			}
			return rawHTMLBytes(existing.data), nil
		case <-ctx.Done():
			return ui.Content{}, ctx.Err()
		}
	}
	call := &fragmentCall{done: make(chan struct{})}
	fragmentFlightCalls[fk] = call
	fragmentFlightMu.Unlock()

	defer func() {
		fragmentFlightMu.Lock()
		delete(fragmentFlightCalls, fk)
		fragmentFlightMu.Unlock()
		close(call.done)
	}()

	content, err := render(ctx)
	if err != nil {
		call.err = err
		return ui.Content{}, err
	}
	var renderer ui.Renderer
	rendered, err := renderer.Render(ctx, content)
	if err != nil {
		call.err = err
		return ui.Content{}, err
	}
	if err := client.Set(ctx, key, rendered, ttl); err != nil {
		call.err = err
		return ui.Content{}, err
	}
	call.data = rendered
	return rawHTMLBytes(rendered), nil
}

package storage

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"
)

// ErrNoURL reports that a store cannot address an object by URL.
var ErrNoURL = errors.New("storage: store has no URL for objects")

// URLOptions controls URLs produced by URLer stores.
type URLOptions struct {
	// Expires is the lifetime of a signed URL. Zero uses the store default.
	Expires time.Duration
	// Signed requests a signed URL even when the store has a public base URL.
	Signed bool
	// Filename, when set, asks the provider to serve the object as an
	// attachment with this download name. It implies a signed URL.
	Filename string
	// ContentType, when set, overrides the served Content-Type, for example
	// for extensionless upload keys. It implies a signed URL.
	ContentType string
}

// URLer is implemented by stores that can give browsers a URL for an object:
// a public URL, or a time-limited signed GET URL for a private object.
type URLer interface {
	URL(ctx context.Context, key string, opts URLOptions) (string, error)
}

// URL returns a browser URL for key when store implements URLer, and ErrNoURL
// otherwise.
func URL(ctx context.Context, store Store, key string, opts URLOptions) (string, error) {
	u, ok := store.(URLer)
	if !ok {
		return "", ErrNoURL
	}
	return u.URL(ctx, key, opts)
}

// JoinURL appends key to base, escaping each key segment. Validate key first.
func JoinURL(base, key string) string {
	segments := strings.Split(key, "/")
	for i, s := range segments {
		segments[i] = url.PathEscape(s)
	}
	return strings.TrimRight(base, "/") + "/" + strings.Join(segments, "/")
}

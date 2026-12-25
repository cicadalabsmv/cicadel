package cache

import (
	"context"
	"crypto/sha256"
	"strconv"
	"time"
)

// CounterSeries groups indexed counters by identity, for example one counter
// per client per time window. It is safe for concurrent use.
type CounterSeries struct {
	client *Client
	prefix string
}

// CounterSeries reserves the logical prefix for the caller's counters.
// Choose an unambiguous prefix distinct from other keys in the alias.
// Identity and index are framed and hashed together with the alias and prefix,
// so even long identities produce a single fixed-size backend key.
func (c *Client) CounterSeries(prefix string) CounterSeries {
	return CounterSeries{client: c, prefix: c.prefix + prefix}
}

func (s CounterSeries) key(identity string, index int64) string {
	// Keep the existing decimal length framing for shared rate limits.
	const framing = 2*20 + 2 // two decimal int64s and two separators
	var buf [256]byte
	if len(s.prefix)+len(identity) <= len(buf)-framing {
		b := append(buf[:0], s.prefix...)
		b = strconv.AppendInt(b, int64(len(identity)), 10)
		b = append(b, ':')
		b = append(b, identity...)
		b = append(b, ':')
		b = strconv.AppendInt(b, index, 10)
		return backendKey(sha256.Sum256(b))
	}
	return s.longKey(identity, index)
}

// Feed arbitrary-length identities to the hash with bounded scratch space.
func (s CounterSeries) longKey(identity string, index int64) string {
	h := sha256.New()
	var buf [512]byte
	write := func(v string) {
		for len(v) > 0 {
			n := copy(buf[:], v)
			h.Write(buf[:n])
			v = v[n:]
		}
	}
	write(s.prefix)
	h.Write(append(strconv.AppendInt(buf[:0], int64(len(identity)), 10), ':'))
	write(identity)
	buf[0] = ':'
	h.Write(strconv.AppendInt(buf[:1], index, 10))
	var sum [sha256.Size]byte
	h.Sum(sum[:0])
	return backendKey(sum)
}

// Increment adds delta to one counter under the same rules as Client.Increment.
func (s CounterSeries) Increment(ctx context.Context, identity string, index, delta int64, ttl time.Duration) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return s.client.increment(ctx, s.key(identity, index), delta, ttl)
}

// Get reads one counter as decimal ASCII under the same rules as Client.Get.
func (s CounterSeries) Get(ctx context.Context, identity string, index int64) ([]byte, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	return s.client.get(ctx, s.key(identity, index))
}

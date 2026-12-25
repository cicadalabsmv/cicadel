package storage

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sync"
)

var (
	defaultHTTPTransportOnce sync.Once
	defaultHTTPTransportVal  *http.Transport
)

func defaultHTTPTransport() *http.Transport {
	defaultHTTPTransportOnce.Do(func() {
		var tr *http.Transport
		if base, ok := http.DefaultTransport.(*http.Transport); ok && base != nil {
			tr = base.Clone()
		} else {
			tr = &http.Transport{Proxy: http.ProxyFromEnvironment}
		}
		if tr.TLSClientConfig == nil {
			tr.TLSClientConfig = &tls.Config{}
		}
		if tr.TLSClientConfig.MinVersion < tls.VersionTLS13 {
			tr.TLSClientConfig.MinVersion = tls.VersionTLS13
		}
		defaultHTTPTransportVal = tr
	})
	return defaultHTTPTransportVal
}

// SignedURL returns a provider-issued URL for a trusted configured object store.
// Implementations own signing, credentials and bucket selection. Never accept
// endpoint URLs from an HTTP request. A signed URL must not be logged.
type SignedURL func(context.Context, string, string) (string, error)

// HTTP stores objects over HTTPS using caller-issued signed URLs. Client is
// required (to enforce an explicit timeout). When Client.Transport is nil,
// requests use a cloned http.DefaultTransport with TLS 1.3 minimum (offering
// hybrid ML-KEM key exchange first in Go 1.26); a non-nil Client.Transport is
// used as configured.
type HTTP struct {
	Client   *http.Client
	URL      SignedURL
	MaxBytes int64
}

const (
	httpDrainLimitBytes = 64 << 10
	httpPutSpoolCutoff  = 256 << 10
)

func drainAndClose(body io.ReadCloser) error {
	if body == nil {
		return nil
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(body, httpDrainLimitBytes))
	return body.Close()
}

func knownHTTPSize(r io.Reader) (int64, bool) {
	switch v := r.(type) {
	case interface{ Len() int }:
		return int64(v.Len()), true
	case *os.File:
		info, err := v.Stat()
		if err != nil || !info.Mode().IsRegular() {
			return 0, false
		}
		offset, err := v.Seek(0, io.SeekCurrent)
		if err != nil {
			return 0, false
		}
		if offset > info.Size() {
			return 0, true
		}
		return info.Size() - offset, true
	}
	if sized, ok := r.(interface{ Size() int64 }); ok {
		if seeker, ok := r.(io.Seeker); ok {
			if offset, err := seeker.Seek(0, io.SeekCurrent); err == nil {
				rem := sized.Size() - offset
				if rem < 0 {
					rem = 0
				}
				return rem, true
			}
		}
	}
	return 0, false
}

func (s HTTP) requestWithLength(ctx context.Context, method, key string, body io.Reader, contentLength int64) (*http.Response, error) {
	if e := ValidateKey(key); e != nil {
		return nil, e
	}
	if s.Client == nil || s.URL == nil || s.MaxBytes <= 0 {
		return nil, fmt.Errorf("object store requires client, signer and upload limit")
	}
	endpoint, e := s.URL(ctx, method, key)
	if e != nil {
		return nil, e
	}
	u, e := url.Parse(endpoint)
	if e != nil || u.Scheme != "https" || u.Host == "" {
		return nil, fmt.Errorf("object store requires HTTPS")
	}
	req, e := http.NewRequestWithContext(ctx, method, endpoint, body)
	if e != nil {
		return nil, e
	}
	if contentLength >= 0 {
		req.ContentLength = contentLength
	}
	client := *s.Client
	if client.Transport == nil {
		client.Transport = defaultHTTPTransport()
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, e := client.Do(req)
	if e != nil {
		return nil, fmt.Errorf("object storage request failed")
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		_ = drainAndClose(res.Body)
		return nil, fmt.Errorf("object storage returned status %d", res.StatusCode)
	}
	return res, nil
}
func (s HTTP) request(ctx context.Context, method, key string, body io.Reader) (*http.Response, error) {
	return s.requestWithLength(ctx, method, key, body, -1)
}
func (s HTTP) Put(ctx context.Context, key string, r io.Reader) error {
	if s.MaxBytes <= 0 {
		return fmt.Errorf("positive upload limit required")
	}
	if size, ok := knownHTTPSize(r); ok {
		if size > s.MaxBytes {
			return fmt.Errorf("upload exceeds size limit")
		}
		res, e := s.requestWithLength(ctx, "PUT", key, io.LimitReader(contextReader{ctx, r}, size), size)
		if e != nil {
			return e
		}
		return drainAndClose(res.Body)
	}
	// Unknown-size reader: buffer up to httpPutSpoolCutoff in memory and spill
	// larger streams to a temp file so MaxBytes is enforced without OOMing.
	memCap := int64(httpPutSpoolCutoff)
	if s.MaxBytes < memCap {
		memCap = s.MaxBytes
	}
	limited := io.LimitReader(contextReader{ctx, r}, s.MaxBytes+1)
	var mem bytes.Buffer
	n, e := io.Copy(&mem, io.LimitReader(limited, memCap+1))
	if e != nil {
		return e
	}
	if n > s.MaxBytes {
		return fmt.Errorf("upload exceeds size limit")
	}
	if n <= memCap {
		res, e := s.requestWithLength(ctx, "PUT", key, bytes.NewReader(mem.Bytes()), n)
		if e != nil {
			return e
		}
		return drainAndClose(res.Body)
	}
	spool, e := os.CreateTemp("", "cicadel-http-put-*")
	if e != nil {
		return e
	}
	defer os.Remove(spool.Name())
	defer spool.Close()
	if _, e := spool.Write(mem.Bytes()); e != nil {
		return e
	}
	mem.Reset()
	extra, e := io.Copy(spool, limited)
	if e != nil {
		return e
	}
	total := n + extra
	if total > s.MaxBytes {
		return fmt.Errorf("upload exceeds size limit")
	}
	if _, e := spool.Seek(0, io.SeekStart); e != nil {
		return e
	}
	res, e := s.requestWithLength(ctx, "PUT", key, io.LimitReader(contextReader{ctx, spool}, total), total)
	if e != nil {
		return e
	}
	return drainAndClose(res.Body)
}
func (s HTTP) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	res, e := s.request(ctx, "GET", key, nil)
	if e != nil {
		return nil, e
	}
	return res.Body, nil
}
func (s HTTP) Delete(ctx context.Context, key string) error {
	res, e := s.request(ctx, "DELETE", key, nil)
	if e != nil {
		return e
	}
	return drainAndClose(res.Body)
}

// Package s3 implements storage.Store for S3-compatible object storage such as
// AWS S3, Cloudflare R2, MinIO and Railway buckets. Requests use AWS Signature
// Version 4. Private objects are served with presigned GET URLs; public
// buckets can be addressed through a configured public base URL.
package s3

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"strconv"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/storage"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

const (
	// DefaultURLExpiry is the signed URL lifetime when none is configured.
	DefaultURLExpiry = 15 * time.Minute
	// MaxURLExpiry is the longest lifetime SigV4 presigned URLs allow.
	MaxURLExpiry = 7 * 24 * time.Hour
)

// Config describes one bucket. Keep credentials out of source control.
type Config struct {
	// Endpoint is the service base URL, for example
	// "https://<account>.r2.cloudflarestorage.com" or "http://localhost:9000".
	// Empty means AWS S3 ("https://s3.amazonaws.com"). Plain http is accepted
	// for local development services only.
	Endpoint string
	// Region signs requests: "us-east-1" for AWS default, "auto" for R2.
	// Empty lets the client discover the bucket region with an extra request.
	Region          string
	Bucket          string
	AccessKeyID     string
	SecretAccessKey string
	// SessionToken is set for temporary credentials only.
	SessionToken string
	// PathStyle forces https://endpoint/bucket/key addressing. Otherwise AWS
	// and other known hosts use virtual-hosted style (https://bucket.endpoint/key)
	// and custom endpoints use path style.
	PathStyle bool
	// VirtualHosted forces https://bucket.endpoint/key addressing for providers
	// that require it. It cannot be combined with PathStyle.
	VirtualHosted bool
	// PublicBaseURL is where a public bucket (or a CDN in front of it) serves
	// objects, for example "https://pub-xyz.r2.dev" or
	// "https://bucket.s3.us-east-1.amazonaws.com". When set, URL returns
	// unsigned public URLs unless signing is requested.
	PublicBaseURL string
	// MaxBytes bounds every Put. Required.
	MaxBytes int64
	// URLExpiry is the default signed URL lifetime (DefaultURLExpiry if zero).
	URLExpiry time.Duration
	// Transport overrides the HTTP transport, for timeouts, proxies, legacy
	// TLS 1.2 endpoints or tests. When nil and Endpoint uses https, New builds
	// a default transport with TLS 1.3 minimum (offering Go 1.26's hybrid
	// ML-KEM key exchange first while retaining classical TLS 1.3 fallback).
	Transport http.RoundTripper
}

// ParseURL reads a configuration URL of the form
//
//	s3://ACCESS_KEY_ID:SECRET_ACCESS_KEY@BUCKET?endpoint=https://host&region=auto&path_style=true&public_url=https://cdn.example.com&max_bytes=10485760&url_expiry=15m
//
// Percent-encode the key and secret. Every query parameter is optional.
func ParseURL(raw string) (Config, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "s3" || u.Host == "" || (u.Path != "" && u.Path != "/") {
		return Config{}, errors.New("s3: configuration URL must look like s3://KEY:SECRET@BUCKET?endpoint=...")
	}
	c := Config{Bucket: u.Host}
	if u.User != nil {
		c.AccessKeyID = u.User.Username()
		c.SecretAccessKey, _ = u.User.Password()
	}
	q := u.Query()
	for name := range q {
		switch name {
		case "endpoint", "region", "path_style", "virtual_hosted", "public_url", "max_bytes", "url_expiry", "session_token":
		default:
			return Config{}, fmt.Errorf("s3: unknown configuration parameter %q", name)
		}
	}
	c.Endpoint, c.Region, c.PublicBaseURL, c.SessionToken = q.Get("endpoint"), q.Get("region"), q.Get("public_url"), q.Get("session_token")
	if v := q.Get("path_style"); v != "" {
		if c.PathStyle, err = strconv.ParseBool(v); err != nil {
			return Config{}, errors.New("s3: path_style must be a boolean")
		}
	}
	if v := q.Get("virtual_hosted"); v != "" {
		if c.VirtualHosted, err = strconv.ParseBool(v); err != nil {
			return Config{}, errors.New("s3: virtual_hosted must be a boolean")
		}
	}
	if v := q.Get("max_bytes"); v != "" {
		if c.MaxBytes, err = strconv.ParseInt(v, 10, 64); err != nil {
			return Config{}, errors.New("s3: max_bytes must be an integer")
		}
	}
	if v := q.Get("url_expiry"); v != "" {
		if c.URLExpiry, err = time.ParseDuration(v); err != nil {
			return Config{}, errors.New("s3: url_expiry must be a duration such as 15m")
		}
	}
	return c, nil
}

// Store is an S3-compatible storage.Store and storage.URLer. It is safe for
// concurrent use.
type Store struct {
	client    *minio.Client
	bucket    string
	maxBytes  int64
	expiry    time.Duration
	publicURL string
}

var (
	_ storage.Store = (*Store)(nil)
	_ storage.URLer = (*Store)(nil)
)

// New validates c and returns a Store. It makes no network request.
func New(c Config) (*Store, error) {
	if c.Bucket == "" || c.AccessKeyID == "" || c.SecretAccessKey == "" {
		return nil, errors.New("s3: bucket, access key ID and secret access key are required")
	}
	if c.MaxBytes <= 0 {
		return nil, errors.New("s3: positive upload limit required")
	}
	if c.URLExpiry == 0 {
		c.URLExpiry = DefaultURLExpiry
	}
	if c.URLExpiry < time.Second || c.URLExpiry > MaxURLExpiry {
		return nil, errors.New("s3: URL expiry must be between one second and seven days")
	}
	if c.Endpoint == "" {
		c.Endpoint = "https://s3.amazonaws.com"
	}
	endpoint, err := url.Parse(c.Endpoint)
	if err != nil || (endpoint.Scheme != "https" && endpoint.Scheme != "http") || endpoint.Host == "" ||
		(endpoint.Path != "" && endpoint.Path != "/") || endpoint.User != nil || endpoint.RawQuery != "" {
		return nil, errors.New("s3: endpoint must be an http or https base URL without a path")
	}
	if c.PublicBaseURL != "" {
		public, err := url.Parse(c.PublicBaseURL)
		if err != nil || (public.Scheme != "https" && public.Scheme != "http") || public.Host == "" || public.RawQuery != "" {
			return nil, errors.New("s3: public base URL must be an http or https URL")
		}
	}
	if c.PathStyle && c.VirtualHosted {
		return nil, errors.New("s3: choose path-style or virtual-hosted addressing, not both")
	}
	lookup := minio.BucketLookupAuto
	if c.PathStyle {
		lookup = minio.BucketLookupPath
	} else if c.VirtualHosted {
		lookup = minio.BucketLookupDNS
	}
	secure := endpoint.Scheme == "https"
	transport := c.Transport
	if transport == nil && secure {
		tr, err := defaultHTTPSTransport()
		if err != nil {
			return nil, fmt.Errorf("s3: %w", err)
		}
		transport = tr
	}
	client, err := minio.New(endpoint.Host, &minio.Options{
		Creds:        credentials.NewStaticV4(c.AccessKeyID, c.SecretAccessKey, c.SessionToken),
		Secure:       secure,
		Region:       c.Region,
		BucketLookup: lookup,
		Transport:    transport,
	})
	if err != nil {
		return nil, fmt.Errorf("s3: %w", err)
	}
	return &Store{client: client, bucket: c.Bucket, maxBytes: c.MaxBytes, expiry: c.URLExpiry, publicURL: c.PublicBaseURL}, nil
}

func defaultHTTPSTransport() (*http.Transport, error) {
	tr, err := minio.DefaultTransport(true)
	if err != nil {
		return nil, err
	}
	if tr.TLSClientConfig == nil {
		tr.TLSClientConfig = &tls.Config{}
	}
	if tr.TLSClientConfig.MinVersion < tls.VersionTLS13 {
		tr.TLSClientConfig.MinVersion = tls.VersionTLS13
	}
	return tr, nil
}

const s3SpoolCutoff = 256 << 10

// Put uploads r to key. Readers with a known length (*os.File, *bytes.Reader,
// *strings.Reader, *io.SectionReader / multipart.File) stream directly; small
// unknown-size readers buffer in memory up to 256 KiB and larger ones spill to
// a temporary file so the size limit is enforced before anything is written to
// the bucket. The Content-Type comes from the key's extension, else
// application/octet-stream.
func (s *Store) Put(ctx context.Context, key string, r io.Reader) error {
	if err := storage.ValidateKey(key); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	size, ok := knownSize(r)
	if !ok {
		memCap := int64(s3SpoolCutoff)
		if s.maxBytes < memCap {
			memCap = s.maxBytes
		}
		limited := io.LimitReader(r, s.maxBytes+1)
		var mem bytes.Buffer
		n, err := io.Copy(&mem, io.LimitReader(limited, memCap+1))
		if err != nil {
			return err
		}
		if n > s.maxBytes {
			return errors.New("upload exceeds size limit")
		}
		if n <= memCap {
			r, size = bytes.NewReader(mem.Bytes()), n
		} else {
			spool, err := os.CreateTemp("", "cicadel-s3-*")
			if err != nil {
				return err
			}
			defer os.Remove(spool.Name())
			defer spool.Close()
			if _, err := spool.Write(mem.Bytes()); err != nil {
				return err
			}
			mem.Reset()
			extra, err := io.Copy(spool, limited)
			if err != nil {
				return err
			}
			if _, err := spool.Seek(0, io.SeekStart); err != nil {
				return err
			}
			r, size = spool, n+extra
		}
	}
	if size > s.maxBytes {
		return errors.New("upload exceeds size limit")
	}
	contentType := mime.TypeByExtension(path.Ext(key))
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	// Never send legacy Content-MD5; use SHA-256 when minio-go attaches
	// automatic part checksums (multipart uploads). Note: minio-go's forced
	// PutObjectOptions.Checksum requires Client TrailingHeaders (aws-chunked
	// trailers), which breaks S3-compatible servers that do not implement
	// STREAMING-*-TRAILER (including gofakes3 and GCS S3 interop).
	_, err := s.client.PutObject(ctx, s.bucket, key, io.LimitReader(r, size), size, minio.PutObjectOptions{
		ContentType:    contentType,
		AutoChecksum:   minio.ChecksumSHA256,
		SendContentMd5: false,
	})
	return wrap(err)
}

func knownSize(r io.Reader) (int64, bool) {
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

// Open returns the object's content. A missing object matches fs.ErrNotExist.
func (s *Store) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := storage.ValidateKey(key); err != nil {
		return nil, err
	}
	object, err := s.client.GetObject(ctx, s.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, wrap(err)
	}
	if _, err := object.Stat(); err != nil {
		object.Close()
		return nil, wrap(err)
	}
	return object, nil
}

// Delete removes key. S3 deletes succeed for missing objects.
func (s *Store) Delete(ctx context.Context, key string) error {
	if err := storage.ValidateKey(key); err != nil {
		return err
	}
	return wrap(s.client.RemoveObject(ctx, s.bucket, key, minio.RemoveObjectOptions{}))
}

// Info describes a stored object.
type Info struct {
	Size        int64
	ContentType string
	// ETag is the opaque S3 concurrency tag returned by the object store.
	// Do not treat it as a cryptographic digest: many S3 implementations
	// compute single-part ETags with MD5 or composite multipart hashes.
	ETag         string
	LastModified time.Time
}

// Stat returns object metadata. A missing object matches fs.ErrNotExist. Use
// it to check objects uploaded directly by browsers through PresignPut. Treat
// Info.ETag as an opaque concurrency token, not a cryptographic digest.
func (s *Store) Stat(ctx context.Context, key string) (Info, error) {
	if err := storage.ValidateKey(key); err != nil {
		return Info{}, err
	}
	info, err := s.client.StatObject(ctx, s.bucket, key, minio.StatObjectOptions{})
	if err != nil {
		return Info{}, wrap(err)
	}
	return Info{Size: info.Size, ContentType: info.ContentType, ETag: info.ETag, LastModified: info.LastModified}, nil
}

// URL returns the public URL of key when PublicBaseURL is configured and
// opts asks for no signing, download name or content type. Otherwise it returns
// a presigned GET URL valid for opts.Expires (or the configured default).
// Treat signed URLs as bearer credentials: do not log them.
func (s *Store) URL(ctx context.Context, key string, opts storage.URLOptions) (string, error) {
	if err := storage.ValidateKey(key); err != nil {
		return "", err
	}
	if s.publicURL != "" && !opts.Signed && opts.Filename == "" && opts.ContentType == "" {
		return storage.JoinURL(s.publicURL, key), nil
	}
	expires, err := s.lifetime(opts.Expires)
	if err != nil {
		return "", err
	}
	params := url.Values{}
	if opts.Filename != "" {
		disposition := mime.FormatMediaType("attachment", map[string]string{"filename": opts.Filename})
		if disposition == "" {
			return "", errors.New("s3: invalid download filename")
		}
		params.Set("response-content-disposition", disposition)
	}
	if opts.ContentType != "" {
		if _, _, err := mime.ParseMediaType(opts.ContentType); err != nil {
			return "", errors.New("s3: invalid content type")
		}
		params.Set("response-content-type", opts.ContentType)
	}
	u, err := s.client.PresignedGetObject(ctx, s.bucket, key, expires, params)
	if err != nil {
		return "", wrap(err)
	}
	return u.String(), nil
}

// PresignPut returns a URL a browser can PUT the object body to directly,
// valid for expires (zero uses the configured default). A presigned PUT cannot
// bound the upload size: after the browser reports completion, check the
// object with Stat and delete it if it is too large or unexpected.
func (s *Store) PresignPut(ctx context.Context, key string, expires time.Duration) (string, error) {
	if err := storage.ValidateKey(key); err != nil {
		return "", err
	}
	expires, err := s.lifetime(expires)
	if err != nil {
		return "", err
	}
	u, err := s.client.PresignedPutObject(ctx, s.bucket, key, expires)
	if err != nil {
		return "", wrap(err)
	}
	return u.String(), nil
}

func (s *Store) lifetime(d time.Duration) (time.Duration, error) {
	if d == 0 {
		return s.expiry, nil
	}
	if d < time.Second || d > MaxURLExpiry {
		return 0, errors.New("s3: URL expiry must be between one second and seven days")
	}
	return d, nil
}

func wrap(err error) error {
	if err == nil {
		return nil
	}
	switch minio.ToErrorResponse(err).Code {
	case "NoSuchKey", "NotFound":
		return fmt.Errorf("s3: %w", fs.ErrNotExist)
	}
	return fmt.Errorf("s3: %w", err)
}

// String omits credentials so a printed Config never leaks the secret.
func (c Config) String() string {
	return "s3.Config{Endpoint:" + c.Endpoint + " Region:" + c.Region + " Bucket:" + c.Bucket + "}"
}

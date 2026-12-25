package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"sync"

	"github.com/cicadalabsmv/cicadel/pkg/response"
)

const maxBoundaryBodyBytes = 2 << 20

var apiCapturePool = sync.Pool{
	New: func() any {
		return &apiCapture{header: make(http.Header, 8)}
	},
}

// Boundary normalizes failures from an API router or middleware to Error.
// It buffers responses up to 2 MiB so a handler panic cannot leak a partial
// response. JSON API routes must not stream through this boundary.
func Boundary(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capture := apiCapturePool.Get().(*apiCapture)
		capture.status = http.StatusOK
		capture.wrote = false
		capture.overflow = false
		capture.isErrorEnvelope = false
		capture.prepared = nil
		capture.body.Reset()
		defer func() {
			panicked := recover() != nil
			overflow := capture.overflow
			status := capture.status
			isErrEnv := capture.isErrorEnvelope
			prepared := capture.prepared
			capture.prepared = nil

			if panicked || overflow {
				releasePreparedBuf(prepared)
				releaseAPICapture(capture)
				_ = Fail(w, http.StatusInternalServerError, "internal_error", "Internal server error", nil)
				return
			}

			dst := w.Header()
			copyCapturedHeaders(w, capture.header)
			clear(capture.header)

			if status >= 400 {
				dst.Del("Content-Length")
				dst.Del("Content-Encoding")
				dst.Del("ETag")
				if isErrEnv {
					w.WriteHeader(status)
					if prepared != nil {
						_, _ = w.Write(prepared.Bytes())
						releasePreparedBuf(prepared)
					} else {
						_, _ = w.Write(capture.body.Bytes())
					}
					releaseAPICapture(capture)
					return
				}
				var payload []byte
				if prepared != nil {
					payload = prepared.Bytes()
				} else {
					payload = capture.body.Bytes()
				}
				var envelope Error
				if strings.HasPrefix(dst.Get("Content-Type"), "application/json") && json.Unmarshal(payload, &envelope) == nil && envelope.Code != "" && envelope.Message != "" {
					releasePreparedBuf(prepared)
					releaseAPICapture(capture)
					_ = Fail(w, status, envelope.Code, envelope.Message, envelope.Fields)
					return
				}
				releasePreparedBuf(prepared)
				releaseAPICapture(capture)
				code := statusCode(status)
				_ = Fail(w, status, code, http.StatusText(status), nil)
				return
			}

			w.WriteHeader(status)
			if prepared != nil {
				_, _ = w.Write(prepared.Bytes())
				releasePreparedBuf(prepared)
			} else if capture.body.Len() > 0 {
				_, _ = w.Write(capture.body.Bytes())
			}
			releaseAPICapture(capture)
		}()
		next.ServeHTTP(capture, r)
	})
}

func copyCapturedHeaders(w http.ResponseWriter, src http.Header) {
	dst := w.Header()
	for key, values := range src {
		switch http.CanonicalHeaderKey(key) {
		case "Vary":
			response.AddVary(w, values...)
		case "Set-Cookie":
			for _, v := range values {
				dst.Add("Set-Cookie", v)
			}
		default:
			dst[key] = append([]string(nil), values...)
		}
	}
}

func releaseAPICapture(c *apiCapture) {
	if len(c.header) > 0 {
		clear(c.header)
	}
	if c.body.Cap() > maxPooledAPIBufCap {
		c.body = bytes.Buffer{}
	} else {
		c.body.Reset()
	}
	c.prepared = nil
	c.wrote = false
	c.overflow = false
	c.isErrorEnvelope = false
	c.status = http.StatusOK
	apiCapturePool.Put(c)
}

func statusCode(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "bad_request"
	case http.StatusUnauthorized:
		return "unauthorized"
	case http.StatusForbidden:
		return "forbidden"
	case http.StatusNotFound:
		return "not_found"
	case http.StatusMethodNotAllowed:
		return "method_not_allowed"
	case http.StatusRequestEntityTooLarge:
		return "payload_too_large"
	case http.StatusUnsupportedMediaType:
		return "unsupported_media_type"
	case http.StatusTooManyRequests:
		return "rate_limited"
	default:
		return "http_error"
	}
}

type apiCapture struct {
	header          http.Header
	body            bytes.Buffer
	prepared        *bytes.Buffer // owned pooled buffer handed off without copying
	status          int
	wrote           bool
	overflow        bool
	isErrorEnvelope bool
}

func (c *apiCapture) Header() http.Header { return c.header }
func (c *apiCapture) WriteHeader(status int) {
	if !c.wrote {
		c.status = status
		c.wrote = true
	}
}
func (c *apiCapture) Write(data []byte) (int, error) {
	if !c.wrote {
		c.WriteHeader(http.StatusOK)
	}
	if c.prepared != nil {
		// Materialize prepared buffer if a caller unexpectedly performs extra writes.
		if c.prepared.Len()+len(data) > maxBoundaryBodyBytes {
			c.overflow = true
			return 0, http.ErrBodyNotAllowed
		}
		_, _ = c.body.Write(c.prepared.Bytes())
		releasePreparedBuf(c.prepared)
		c.prepared = nil
	}
	if c.body.Len()+len(data) > maxBoundaryBodyBytes {
		c.overflow = true
		return 0, http.ErrBodyNotAllowed
	}
	return c.body.Write(data)
}

// takePrepared hands off an already-encoded pooled buffer directly to Boundary
// without duplicating its bytes into c.body.
func (c *apiCapture) takePrepared(status int, buf *bytes.Buffer) bool {
	if c.wrote || c.body.Len() != 0 || c.prepared != nil {
		return false
	}
	if buf.Len() > maxBoundaryBodyBytes {
		c.overflow = true
		return false
	}
	c.status = status
	c.wrote = true
	c.prepared = buf
	return true
}

func (c *apiCapture) writeErrorEnvelope(status int, env Error) error {
	buf := getPreparedBuf()
	if err := json.NewEncoder(buf).Encode(env); err != nil {
		releasePreparedBuf(buf)
		return err
	}
	c.header.Set("Content-Type", "application/json; charset=utf-8")
	if c.takePrepared(status, buf) {
		c.isErrorEnvelope = true
		return nil
	}
	defer releasePreparedBuf(buf)
	c.WriteHeader(status)
	_, err := c.Write(buf.Bytes())
	return err
}

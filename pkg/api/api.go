// Package api supplies bounded JSON parsing, pagination and consistent errors.
package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/cicadalabsmv/cicadel/pkg/response"
)

// MaxBodyBytes is the default maximum JSON request body size.
const MaxBodyBytes int64 = 1 << 20

const maxPooledAPIBufCap = 64 << 10

var apiReadBufPool = sync.Pool{
	New: func() any {
		return new(bytes.Buffer)
	},
}

type Error struct {
	Code    string            `json:"code"`
	Message string            `json:"message"`
	Fields  map[string]string `json:"fields,omitempty"`
}

func Fail(w http.ResponseWriter, status int, code, message string, fields map[string]string) error {
	if cap, ok := w.(*apiCapture); ok {
		return cap.writeErrorEnvelope(status, Error{code, message, fields})
	}
	return response.JSON(w, status, Error{code, message, fields})
}
func Decode(r *http.Request, dst any) error {
	return DecodeLimited(r, dst, MaxBodyBytes)
}

func isJSONContentType(ct string) bool {
	if ct == "" {
		return false
	}
	if strings.IndexByte(ct, ';') < 0 {
		return strings.EqualFold(strings.TrimSpace(ct), "application/json")
	}
	media, _, err := mime.ParseMediaType(ct)
	return err == nil && media == "application/json"
}

func readLimitedJSONBody(r *http.Request, maxBytes int64) (*bytes.Buffer, error) {
	if maxBytes < 1 {
		return nil, fmt.Errorf("JSON body limit must be positive")
	}
	if !isJSONContentType(r.Header.Get("Content-Type")) {
		return nil, &RequestError{Status: http.StatusUnsupportedMediaType, Code: "unsupported_media_type", Message: "Content-Type must be application/json"}
	}
	buf := apiReadBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	if r.ContentLength > 0 && r.ContentLength <= maxBytes && r.ContentLength <= maxPooledAPIBufCap {
		buf.Grow(int(r.ContentLength))
	}
	if _, err := io.Copy(buf, io.LimitReader(r.Body, maxBytes+1)); err != nil {
		releaseReadBuf(buf)
		return nil, &RequestError{Status: http.StatusBadRequest, Code: "invalid_json", Message: "Could not read JSON body"}
	}
	if int64(buf.Len()) > maxBytes {
		releaseReadBuf(buf)
		return nil, &RequestError{Status: http.StatusRequestEntityTooLarge, Code: "payload_too_large", Message: "JSON body is too large"}
	}
	return buf, nil
}

func releaseReadBuf(buf *bytes.Buffer) {
	if buf == nil || buf.Cap() > maxPooledAPIBufCap {
		return
	}
	buf.Reset()
	apiReadBufPool.Put(buf)
}

func decodeLimitedBytes(data []byte, dst any) error {
	// Check first non-whitespace byte is '{' without copying data to string.
	first := byte(0)
	for i := 0; i < len(data); i++ {
		c := data[i]
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			continue
		}
		first = c
		break
	}
	if first != '{' {
		return &RequestError{Status: http.StatusBadRequest, Code: "invalid_json", Message: "JSON body must be an object"}
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return &RequestError{Status: http.StatusBadRequest, Code: "invalid_json", Message: "Invalid JSON body"}
	}
	if _, err := decoder.Token(); err != io.EOF {
		return &RequestError{Status: http.StatusBadRequest, Code: "invalid_json", Message: "Body must contain exactly one JSON value"}
	}
	return nil
}

// DecodeLimited decodes exactly one JSON object into dst. It rejects unknown
// fields and reads at most maxBytes+1 bytes, without trusting Content-Length.
func DecodeLimited(r *http.Request, dst any, maxBytes int64) error {
	buf, err := readLimitedJSONBody(r, maxBytes)
	if err != nil {
		return err
	}
	defer releaseReadBuf(buf)
	return decodeLimitedBytes(buf.Bytes(), dst)
}

// RequestError is safe to expose to a client through WriteError.
type RequestError struct {
	Status  int
	Code    string
	Message string
	Fields  map[string]string
}

func (e *RequestError) Error() string { return e.Message }

// WriteError sends the same envelope used by Fail for request errors. Unknown
// errors are deliberately hidden from clients.
func WriteError(w http.ResponseWriter, err error) error {
	var requestErr *RequestError
	if errors.As(err, &requestErr) {
		return Fail(w, requestErr.Status, requestErr.Code, requestErr.Message, requestErr.Fields)
	}
	return Fail(w, http.StatusInternalServerError, "internal_error", "Internal server error", nil)
}

type Page struct {
	Limit  int `json:"limit"`
	Offset int `json:"offset"`
}

func Pagination(r *http.Request) (Page, error) {
	p := Page{Limit: 20}
	if r.URL.RawQuery != "" {
		q := r.URL.Query()
		if v := q.Get("limit"); v != "" {
			n, e := strconv.Atoi(v)
			if e != nil {
				return p, fmt.Errorf("limit must be an integer")
			}
			p.Limit = n
		}
		if v := q.Get("offset"); v != "" {
			n, e := strconv.Atoi(v)
			if e != nil {
				return p, fmt.Errorf("offset must be an integer")
			}
			p.Offset = n
		}
	}
	if p.Limit < 1 || p.Limit > 100 || p.Offset < 0 || p.Offset > 1000000 {
		return p, fmt.Errorf("limit must be 1–100 and offset 0–1000000")
	}
	return p, nil
}

type List[T any] struct {
	Results []T  `json:"results"`
	Page    Page `json:"page"`
}

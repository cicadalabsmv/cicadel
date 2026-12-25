package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"sync"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/response"
)

var preparedBufPool = sync.Pool{
	New: func() any {
		return new(bytes.Buffer)
	},
}

func getPreparedBuf() *bytes.Buffer {
	buf := preparedBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	return buf
}

func releasePreparedBuf(buf *bytes.Buffer) {
	if buf == nil || buf.Cap() > maxPooledAPIBufCap {
		return
	}
	buf.Reset()
	preparedBufPool.Put(buf)
}

// WriteOptions controls JSON representation responses. The zero value emits
// a strong ETag on every success.
type WriteOptions struct {
	// OmitETag skips hashing and emitting a tag on unconditional responses.
	// Conditional reads still evaluate and return validators. Resource writes
	// still enforce If-Match against the stored object before mutation.
	OmitETag bool
}

// Projection is an explicit model-to-output mapping. API handlers should
// construct response DTOs here, including nested relations, rather than
// passing GORM models to JSON encoders. A nil Map or identical model/output
// types are rejected.
type Projection[Model, Output any] struct {
	Map func(Model) Output
}

func (p Projection[Model, Output]) project(model Model) (Output, error) {
	var zero Output
	if p.Map == nil || reflect.TypeFor[Model]() == reflect.TypeFor[Output]() {
		return zero, fmt.Errorf("api: explicit distinct output projection is required")
	}
	return p.Map(model), nil
}

// One writes a projected object with an ETag and honors conditional request
// headers through response.CheckPreconditions. Use distinct input and output
// DTOs to keep write-only fields out of responses and read-only fields out of
// accepted input. JSON pointers represent nullable fields.
func (p Projection[Model, Output]) One(w http.ResponseWriter, r *http.Request, status int, model Model) error {
	return p.OneWithOptions(w, r, status, model, WriteOptions{})
}

// OneWithOptions is One with explicit response options.
func (p Projection[Model, Output]) OneWithOptions(w http.ResponseWriter, r *http.Request, status int, model Model, opts WriteOptions) error {
	return p.writeOne(w, r, status, model, opts, true)
}

func (p Projection[Model, Output]) writeOne(w http.ResponseWriter, r *http.Request, status int, model Model, opts WriteOptions, checkPreconditions bool) error {
	out, err := p.project(model)
	if err != nil {
		return err
	}
	return writeRepresentation(w, r, status, out, opts, checkPreconditions)
}

// Many projects a list without ever serializing the model slice.
func (p Projection[Model, Output]) Many(w http.ResponseWriter, r *http.Request, status int, models []Model) error {
	return p.ManyWithOptions(w, r, status, models, WriteOptions{})
}

// ManyWithOptions is Many with explicit response options.
func (p Projection[Model, Output]) ManyWithOptions(w http.ResponseWriter, r *http.Request, status int, models []Model, opts WriteOptions) error {
	if p.Map == nil || reflect.TypeFor[Model]() == reflect.TypeFor[Output]() {
		return fmt.Errorf("api: explicit distinct output projection is required")
	}
	out := make([]Output, 0, len(models))
	for _, model := range models {
		out = append(out, p.Map(model))
	}
	return writeRepresentation(w, r, status, out, opts, true)
}

func encodeRepresentation(value any) (*bytes.Buffer, error) {
	buf := getPreparedBuf()
	if err := json.NewEncoder(buf).Encode(value); err != nil {
		releasePreparedBuf(buf)
		return nil, err
	}
	return buf, nil
}

func representationETag(buf *bytes.Buffer) string {
	// Encode adds exactly one newline to the bytes produced by json.Marshal.
	return response.ETag(buf.Bytes()[:buf.Len()-1])
}

func writeRepresentation(w http.ResponseWriter, r *http.Request, status int, value any, opts WriteOptions, checkPreconditions bool) error {
	if status < 200 || status >= 300 {
		return fmt.Errorf("api: success response requires a 2xx status")
	}
	buf, err := encodeRepresentation(value)
	if err != nil {
		return err
	}
	// Mutations already checked the stored object before saving. Never apply
	// the request's preconditions to the newly written representation.
	if !checkPreconditions {
		if !opts.OmitETag {
			w.Header().Set("Etag", representationETag(buf))
		}
	} else if !opts.OmitETag || len(r.Header["If-Match"]) != 0 || len(r.Header["If-None-Match"]) != 0 {
		if response.CheckPreconditions(w, r, response.Preconditions{ETag: representationETag(buf)}) {
			releasePreparedBuf(buf)
			return nil
		}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if r.Method == http.MethodHead {
		releasePreparedBuf(buf)
		w.WriteHeader(status)
		return nil
	}
	if cap, ok := w.(*apiCapture); ok {
		if cap.takePrepared(status, buf) {
			return nil
		}
	}
	defer releasePreparedBuf(buf)
	w.WriteHeader(status)
	_, err = w.Write(buf.Bytes())
	return err
}

// UTC normalizes an output timestamp before JSON encoding. time.Time's JSON
// representation is RFC3339Nano, so callers retain subsecond precision.
func UTC(t time.Time) time.Time { return t.UTC() }

// UTCTime is an optional output DTO timestamp with the same JSON encoding as
// UTC(t). MarshalText lets encoding/json quote the timestamp directly without
// validating a second JSON document for each time.Time.MarshalJSON result.
type UTCTime time.Time

func (t UTCTime) MarshalText() ([]byte, error) {
	const longestUTC = "2006-01-02T15:04:05.999999999Z"
	return time.Time(t).UTC().AppendText(make([]byte, 0, len(longestUTC)))
}

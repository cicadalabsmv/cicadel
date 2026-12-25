package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/response"
)

func TestProjectionSelectionAndPreconditions(t *testing.T) {
	type user struct {
		ID     int
		Secret string
		Name   string
		Joined time.Time
		Parent *user
	}
	type related struct {
		ID int `json:"id"`
	}
	type output struct {
		ID     int       `json:"id"`
		Name   string    `json:"name"`
		Joined time.Time `json:"joined"`
		Parent *related  `json:"parent"`
	}
	p := Projection[user, output]{Map: func(u user) output {
		o := output{ID: u.ID, Name: u.Name, Joined: UTC(u.Joined)}
		if u.Parent != nil {
			o.Parent = &related{ID: u.Parent.ID}
		}
		return o
	}}
	u := user{ID: 1, Secret: "never serialize", Name: "Ada", Joined: time.Date(2026, 1, 2, 3, 4, 5, 0, time.FixedZone("east", 3600))}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/users/1", nil)
	if err := p.One(w, r, 200, u); err != nil {
		t.Fatal(err)
	}
	if w.Code != 200 || strings.Contains(w.Body.String(), "never serialize") || !strings.Contains(w.Body.String(), `"parent":null`) || !strings.Contains(w.Body.String(), `"joined":"2026-01-02T02:04:05Z"`) {
		t.Fatal(w.Body.String())
	}
	etag := w.Header().Get("ETag")
	if etag == "" {
		t.Fatal("missing ETag")
	}
	r.Header.Set("If-None-Match", etag)
	w = httptest.NewRecorder()
	if err := p.One(w, r, 200, u); err != nil || w.Code != 304 || w.Body.Len() != 0 {
		t.Fatalf("conditional: %v %+v", err, w)
	}
	r.Header.Del("If-None-Match")
	r.Header.Set("If-Match", `"stale"`)
	w = httptest.NewRecorder()
	if err := p.One(w, r, 200, u); err != nil || w.Code != 412 {
		t.Fatalf("precondition: %v %+v", err, w)
	}
	r.Header.Del("If-Match")
	u.Parent = &user{ID: 2, Secret: "related secret"}
	w = httptest.NewRecorder()
	if err := p.Many(w, r, 200, []user{u}); err != nil {
		t.Fatal(err)
	}
	var values []map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &values); err != nil || len(values) != 1 || values[0]["parent"].(map[string]any)["id"] != float64(2) || strings.Contains(w.Body.String(), "secret") {
		t.Fatal(w.Body.String(), err)
	}
}

func TestProjectionRejectsModelOutputIdentity(t *testing.T) {
	type record struct{ Secret string }
	p := Projection[record, record]{Map: func(r record) record { return r }}
	w := httptest.NewRecorder()
	if err := p.One(w, httptest.NewRequest("GET", "/", nil), 200, record{Secret: "x"}); err == nil || w.Body.Len() != 0 {
		t.Fatal("model serialized")
	}
}

func TestRepresentationWireCompatibility(t *testing.T) {
	for _, value := range []any{
		nil,
		map[string]any{"html": "<script>&\u2028\u2029\n", "invalid": "\xff", "raw": json.RawMessage(" { \"x\": true }\n")},
		[]time.Time{{}, UTC(time.Date(2026, 1, 1, 0, 0, 0, 123456789, time.FixedZone("east", 3600)))},
		strings.Repeat("x", maxPooledAPIBufCap+1),
	} {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		wantTag := fmt.Sprintf(`"%x"`, sha256.Sum256(raw))
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			w := httptest.NewRecorder()
			r := httptest.NewRequest(method, "/", nil)
			if err := writeRepresentation(w, r, 200, value, WriteOptions{}, true); err != nil {
				t.Fatal(err)
			}
			want := append(raw, '\n')
			if method == http.MethodHead {
				want = nil
			}
			if !bytes.Equal(w.Body.Bytes(), want) || w.Header().Get("ETag") != wantTag {
				t.Fatalf("%s %T: body length %d, tag %q, want length %d, tag %q", method, value, w.Body.Len(), w.Header().Get("ETag"), len(want), wantTag)
			}
		}
	}
}

func TestUTCTimeWireCompatibility(t *testing.T) {
	for _, stamp := range []time.Time{
		{},
		time.Date(2026, 1, 1, 0, 5, 6, 123456789, time.FixedZone("east", 5*3600)),
		time.Date(1999, 12, 31, 23, 0, 1, 120000000, time.FixedZone("west", -3600)),
		time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC),
	} {
		want, wantErr := json.Marshal(UTC(stamp))
		got, err := json.Marshal(UTCTime(stamp))
		if (err == nil) != (wantErr == nil) || !bytes.Equal(got, want) {
			t.Errorf("%v: got %s, %v; want %s, %v", stamp, got, err, want, wantErr)
		}
	}
}

func TestProjectionOmitETag(t *testing.T) {
	p := noteResource(nil, "/api/v1/").Projection
	obj := apiNote{ID: 1, Title: "first"}
	opts := WriteOptions{OmitETag: true}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	w := httptest.NewRecorder()
	if err := p.OneWithOptions(w, r, 200, obj, opts); err != nil {
		t.Fatal(err)
	}
	if w.Header().Get("ETag") != "" || w.Body.String() != "{\"id\":1,\"title\":\"first\"}\n" {
		t.Fatal(w.Header(), w.Body)
	}
	w = httptest.NewRecorder()
	if err := p.ManyWithOptions(w, r, 200, []apiNote{obj}, opts); err != nil {
		t.Fatal(err)
	}
	if w.Header().Get("ETag") != "" || w.Body.String() != "[{\"id\":1,\"title\":\"first\"}]\n" {
		t.Fatal(w.Header(), w.Body)
	}
	r.Header.Add("If-None-Match", `"other"`)
	r.Header.Add("If-None-Match", response.ETag([]byte(`{"id":1,"title":"first"}`)))
	w = httptest.NewRecorder()
	if err := p.OneWithOptions(w, r, 200, obj, opts); err != nil || w.Code != 304 || w.Body.Len() != 0 || w.Header().Get("ETag") == "" {
		t.Fatalf("conditional read: %v %+v", err, w)
	}
}

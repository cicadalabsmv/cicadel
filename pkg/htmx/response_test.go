package htmx_test

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/htmx"
)

func TestTriggerAccumulates(t *testing.T) {
	w := httptest.NewRecorder()
	if err := htmx.Trigger(w, "saved", "closeModal"); err != nil {
		t.Fatal(err)
	}
	if err := htmx.TriggerDetail(w, "notify", map[string]any{"level": "info", "message": `<b>"hi"</b>`}); err != nil {
		t.Fatal(err)
	}
	if err := htmx.TriggerDetail(w, "count", 3); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(w.Header().Get(htmx.HeaderTrigger)), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 || got["count"] != float64(3) || got["notify"].(map[string]any)["message"] != `<b>"hi"</b>` {
		t.Fatal(got)
	}
	// A plain comma list set elsewhere is merged too.
	w = httptest.NewRecorder()
	w.Header().Set(htmx.HeaderTrigger, "a, b")
	if err := htmx.Trigger(w, "c"); err != nil || w.Header().Get(htmx.HeaderTrigger) != `{"a":{},"b":{},"c":{}}` {
		t.Fatal(w.Header().Get(htmx.HeaderTrigger), err)
	}
	for _, bad := range []string{"", "a,b", " a", "a\r\nX-Evil: 1", `{"x"}`} {
		if err := htmx.Trigger(httptest.NewRecorder(), bad); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	if err := htmx.TriggerDetail(httptest.NewRecorder(), "x", make(chan int)); err == nil {
		t.Fatal("unencodable detail accepted")
	}
}

func TestNavigationHelpers(t *testing.T) {
	w := httptest.NewRecorder()
	if err := htmx.Redirect(w, "/notes/1?tab=a"); err != nil || w.Code != 200 || w.Header().Get(htmx.HeaderRedirect) != "/notes/1?tab=a" {
		t.Fatal(err, w.Code, w.Header())
	}
	w = httptest.NewRecorder()
	if err := htmx.Location(w, "/notes/"); err != nil || w.Code != 200 || w.Header().Get(htmx.HeaderLocation) != "/notes/" {
		t.Fatal(err, w.Header())
	}
	for _, bad := range []string{"https://evil.test", "//evil.test", "/\t/evil.test", "notes", "/\\evil"} {
		w = httptest.NewRecorder()
		if htmx.Redirect(w, bad) == nil || htmx.Location(w, bad) == nil || htmx.PushURL(w, bad) == nil || htmx.ReplaceURL(w, bad) == nil || len(w.Header()) != 0 {
			t.Fatalf("accepted %q", bad)
		}
	}
	w = httptest.NewRecorder()
	htmx.Refresh(w)
	htmx.Retarget(w, "#errors\r\nX-Evil: 1")
	htmx.Reswap(w, "outerHTML")
	htmx.Reselect(w, "#content")
	if err := htmx.PushURL(w, "/a"); err != nil {
		t.Fatal(err)
	}
	if err := htmx.ReplaceURL(w, "/b"); err != nil {
		t.Fatal(err)
	}
	h := w.Header()
	if h.Get(htmx.HeaderRefresh) != "true" || h.Get(htmx.HeaderRetarget) != "#errorsX-Evil: 1" || h.Get(htmx.HeaderReswap) != "outerHTML" || h.Get(htmx.HeaderReselect) != "#content" || h.Get(htmx.HeaderPushURL) != "/a" || h.Get(htmx.HeaderReplaceURL) != "/b" {
		t.Fatal(h)
	}
	if got := htmx.CSRFHeaders(`a"b`); got != `{"X-CSRF-Token":"a\"b"}` {
		t.Fatal(got)
	}
}

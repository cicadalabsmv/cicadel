package flash_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/alexedwards/scs/v2/memstore"
	"github.com/cicadalabsmv/cicadel/pkg/flash"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
)

func TestRedirectThenShowOnce(t *testing.T) {
	sessions := security.NewSessions(memstore.New(), false)
	messages := flash.New(sessions)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /save", func(w http.ResponseWriter, r *http.Request) {
		if err := messages.Success(r.Context(), "Saved <b>draft</b>"); err != nil {
			t.Error(err)
		}
		if err := messages.Error(r.Context(), "Title & body were trimmed"); err != nil {
			t.Error(err)
		}
		http.Redirect(w, r, "/", http.StatusSeeOther)
	})
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		pending, err := messages.Pop(r.Context())
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		if err := (ui.Renderer{}).HTML(r.Context(), w, 200, flash.List.Call(flash.ListProps{Messages: pending}, ui.NoSlots{})); err != nil {
			t.Error(err)
		}
	})
	server := httptest.NewServer(sessions.LoadAndSave(mux))
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	res, err := client.Post(server.URL+"/save", "text/plain", nil)
	if err != nil {
		t.Fatal(err)
	}
	body := read(t, res)
	for _, want := range []string{`<ul aria-label="Messages">`, `<li role="status" data-level="success">Saved &lt;b&gt;draft&lt;/b&gt;</li>`, `<li role="alert" data-level="error">Title &amp; body were trimmed</li>`} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %s in %s", want, body)
		}
	}
	if strings.Index(body, "Saved") > strings.Index(body, "trimmed") {
		t.Fatal("messages out of order")
	}
	res, err = client.Get(server.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	if body := read(t, res); strings.Contains(body, "<ul") {
		t.Fatalf("message shown twice: %s", body)
	}
	// Another visitor never sees this session's messages.
	other, _ := http.Get(server.URL + "/")
	if body := read(t, other); strings.Contains(body, "Saved") {
		t.Fatal(body)
	}
}

func read(t *testing.T, res *http.Response) string {
	t.Helper()
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestLimitsAndErrors(t *testing.T) {
	sessions := security.NewSessions(memstore.New(), false)
	messages := flash.New(sessions)
	if _, err := messages.Pop(context.Background()); !errors.Is(err, flash.ErrNoSession) {
		t.Fatal(err)
	}
	if err := messages.Info(context.Background(), "x"); !errors.Is(err, flash.ErrNoSession) {
		t.Fatal(err)
	}
	ctx, err := sessions.Load(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []struct {
		level flash.Level
		text  string
	}{{"debug", "x"}, {flash.Info, ""}, {flash.Info, strings.Repeat("x", flash.MaxBytes+1)}, {flash.Info, "\xff"}} {
		if err := messages.Add(ctx, bad.level, bad.text); err == nil {
			t.Fatalf("%+v accepted", bad)
		}
	}
	for range flash.MaxMessages {
		if err := messages.Warning(ctx, "w"); err != nil {
			t.Fatal(err)
		}
	}
	if err := messages.Warning(ctx, "one too many"); err == nil {
		t.Fatal("unbounded messages")
	}
	if peeked, _ := messages.Peek(ctx); len(peeked) != flash.MaxMessages {
		t.Fatal(len(peeked))
	}
	if popped, _ := messages.Pop(ctx); len(popped) != flash.MaxMessages {
		t.Fatal(len(popped))
	}
	if popped, _ := messages.Pop(ctx); len(popped) != 0 {
		t.Fatal(popped)
	}
	sessions.Put(ctx, "cicadel_flash", "{corrupt")
	if _, err := messages.Pop(ctx); err == nil {
		t.Fatal("corrupt state accepted")
	}
	if pending, err := messages.Peek(ctx); err != nil || len(pending) != 0 {
		t.Fatal(pending, err)
	}
	if _, err := (ui.Renderer{}).Render(ctx, flash.List.Call(flash.ListProps{Messages: []flash.Message{{Level: "bogus", Text: "x"}}}, ui.NoSlots{})); err == nil {
		t.Fatal("unknown level rendered")
	}
	if out, err := (ui.Renderer{}).Render(ctx, flash.List.Call(flash.ListProps{}, ui.NoSlots{})); err != nil || len(out) != 0 {
		t.Fatal(string(out), err)
	}
}

func TestConcurrentSessionsAreIsolated(t *testing.T) {
	sessions := security.NewSessions(memstore.New(), false)
	messages := flash.New(sessions)
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			ctx, err := sessions.Load(context.Background(), "")
			if err != nil {
				t.Error(err)
				return
			}
			text := strings.Repeat("m", i+1)
			if err := messages.Info(ctx, text); err != nil {
				t.Error(err)
			}
			got, err := messages.Pop(ctx)
			if err != nil || len(got) != 1 || got[0].Text != text {
				t.Errorf("%v %v", got, err)
			}
		})
	}
	wg.Wait()
}

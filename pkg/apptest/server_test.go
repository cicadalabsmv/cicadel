package apptest_test

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/alexedwards/scs/v2/memstore"
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/mail"
	"github.com/cicadalabsmv/cicadel/pkg/response"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

func TestLiveServerHTTPAndTLS(t *testing.T) {
	t.Parallel()
	app := apptest.New(t, apptest.LiveSettings(), []cicadel.App{{
		Name: "live",
		Routes: []urls.Route{
			urls.Path("GET", "/hello", "hello", func(w http.ResponseWriter, r *http.Request) {
				http.SetCookie(w, &http.Cookie{Name: "seen", Value: "1", Path: "/"})
				w.Header().Set("X-Proto-HTTPS", fmt.Sprint(security.IsHTTPS(r)))
				_, _ = io.WriteString(w, "hello wire")
			}),
			urls.Path("HEAD", "/hello", "hello_head", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-Head", "ok")
				_, _ = io.WriteString(w, "suppressed on wire")
			}),
			urls.Path("GET", "/cookie", "cookie", func(w http.ResponseWriter, r *http.Request) {
				ck, err := r.Cookie("seen")
				if err != nil {
					response.Error(w, http.StatusUnauthorized)
					return
				}
				_, _ = io.WriteString(w, "cookie="+ck.Value)
			}),
			urls.Path("GET", "/stream", "stream", func(w http.ResponseWriter, r *http.Request) {
				_ = response.Stream(w, "text/event-stream", func(out io.Writer) error {
					for i := 1; i <= 3; i++ {
						if _, err := fmt.Fprintf(out, "data: chunk-%d\n\n", i); err != nil {
							return err
						}
					}
					return nil
				})
			}),
			urls.Path("GET", "/redirect", "redirect", func(w http.ResponseWriter, r *http.Request) {
				_ = response.Redirect(w, r, "/hello")
			}),
		},
	}})

	httpSrv := apptest.StartServer(t, app)
	res := httpSrv.Get(t, "/hello").Status(t, 200).Contains(t, "hello wire").NotContains(t, "secret").Header(t, "X-Proto-HTTPS", "false")
	if ck, ok := res.Cookie("seen"); !ok || ck.Value != "1" {
		t.Fatalf("expected Set-Cookie seen=1, got %v %v", ck, ok)
	}
	httpSrv.Get(t, "/cookie").Status(t, 200).Contains(t, "cookie=1")
	// Wire-level HEAD suppresses body on real net/http server.
	headRes := httpSrv.Request(t, http.MethodHead, "/hello", nil, nil).Status(t, 200).Header(t, "X-Head", "ok")
	if len(headRes.Body) != 0 {
		t.Fatalf("HEAD response had body %q", headRes.Body)
	}
	// Streaming over real loopback socket.
	httpSrv.Get(t, "/stream").Status(t, 200).
		HeaderContains(t, "Content-Type", "text/event-stream").
		Contains(t, "data: chunk-1").
		Contains(t, "data: chunk-3")
	// Redirects are not followed automatically.
	httpSrv.Get(t, "/redirect").Redirect(t, http.StatusSeeOther, "/hello")

	// Live TLS server proves security.IsHTTPS and trusted self-signed client.
	tlsSrv := apptest.StartTLSServer(t, app)
	if !tlsSrv.TLS || !strings.HasPrefix(tlsSrv.URL, "https://") {
		t.Fatalf("expected https URL, got %s", tlsSrv.URL)
	}
	tlsSrv.Get(t, "/hello").Status(t, 200).Header(t, "X-Proto-HTTPS", "true")
}

func TestClientMultipartCSRFAndAssertions(t *testing.T) {
	t.Parallel()
	sessions := security.NewSessions(memstore.New(), true)
	app := apptest.New(t, apptest.Settings(), []cicadel.App{{
		Name: "uploads",
		Routes: []urls.Route{
			urls.Path("GET", "/form", "form", func(w http.ResponseWriter, r *http.Request) {
				token := sessions.CSRFToken(r.Context())
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				_, _ = fmt.Fprintf(w, `<form method="post"><input type="hidden" name="csrf_token" value="%s"></form>`, token)
			}),
			urls.Path("POST", "/upload", "upload", func(w http.ResponseWriter, r *http.Request) {
				if err := r.ParseMultipartForm(1 << 20); err != nil {
					response.Error(w, http.StatusBadRequest)
					return
				}
				f, header, err := r.FormFile("doc")
				if err != nil {
					response.Error(w, http.StatusBadRequest)
					return
				}
				defer f.Close()
				data, _ := io.ReadAll(f)
				_ = response.JSON(w, http.StatusCreated, map[string]string{
					"title": r.FormValue("title"),
					"name":  header.Filename,
					"type":  header.Header.Get("Content-Type"),
					"body":  string(data),
				})
			}),
			urls.Path("DELETE", "/items/{id}", "delete", func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			}),
		},
	}}, sessions.LoadAndSave, sessions.CSRF)

	client := apptest.NewClient(app)
	// SubmitMultipart fetches the CSRF token and places csrf_token before the file part.
	client.SubmitMultipart(t, "/form", "/upload", url.Values{"title": {"report"}}, apptest.UploadFile{
		Field:       "doc",
		Filename:    "notes.txt",
		ContentType: "text/plain",
		Body:        []byte("hello upload"),
	}).Status(t, http.StatusCreated).
		HeaderContains(t, "Content-Type", "application/json").
		NoHeader(t, "X-Not-Set").
		NotContains(t, "error").
		JSON(t, `{"title":"report","name":"notes.txt","type":"text/plain","body":"hello upload"}`)

	if ck, ok := client.Cookie("cicadel_session"); !ok || ck.Value == "" {
		t.Fatalf("expected session cookie in client jar, got %v", client.Cookies())
	}

	// PostMultipart without token is rejected by CSRF.
	client.PostMultipart(t, "/upload", url.Values{"title": {"missing"}}, apptest.UploadFile{
		Field: "doc", Filename: "a.txt", Body: []byte("x"),
	}).Status(t, http.StatusForbidden)

	// Delete helper with CSRF header.
	tok := client.CSRFToken(t, "/form")
	client.Delete(t, "/items/42", http.Header{"X-CSRF-Token": {tok}}).Status(t, http.StatusNoContent)
}

func TestMailBoxAndCacheBackends(t *testing.T) {
	t.Parallel()
	box, sender := apptest.NewMail()
	if err := sender.Send(t.Context(), mail.Message{
		From:    "noreply@example.com",
		To:      []string{"alice@example.com"},
		Subject: "Welcome",
		Text:    "Hello Alice",
	}); err != nil {
		t.Fatal(err)
	}
	box.AssertCount(t, 1)
	if got := box.AssertLast(t); got.Subject != "Welcome" {
		t.Fatalf("subject = %q, want Welcome", got.Subject)
	}
	if got := box.AssertSentTo(t, "alice@example.com"); got.Text != "Hello Alice" {
		t.Fatalf("text = %q", got.Text)
	}
	box.Reset()
	box.AssertCount(t, 0)

	c1 := apptest.NewCache(t)
	c2 := apptest.NewCache(t)
	if err := c1.Set(t.Context(), "k", []byte("v"), time.Minute); err != nil {
		t.Fatal(err)
	}
	if v, ok, err := c1.Get(t.Context(), "k"); err != nil || !ok || string(v) != "v" {
		t.Fatalf("c1.Get = %q %v %v", v, ok, err)
	}
	if _, ok, err := c2.Get(t.Context(), "k"); err != nil || ok {
		t.Fatalf("c2 should be isolated from c1: ok=%v err=%v", ok, err)
	}
}

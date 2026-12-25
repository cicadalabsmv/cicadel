package ui_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/a-h/templ"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
)

func TestDeferredResponseMiddlewareFragmentsAndErrors(t *testing.T) {
	t.Parallel()
	wrapLayout := func(next ui.ResponseHandler) ui.ResponseHandler {
		return func(r *http.Request) (*ui.Response, error) {
			resp, err := next(r)
			if err != nil || resp == nil {
				return resp, err
			}
			resp.WithHeader("X-Wrapped", "yes")
			resp.Wrap(func(inner ui.Content) ui.Content {
				return ui.Fragment(templ.ComponentFunc(func(ctx context.Context, w io.Writer) error {
					if _, err := io.WriteString(w, "<main>"); err != nil {
						return err
					}
					if err := inner.Render(ctx, w); err != nil {
						return err
					}
					_, err := io.WriteString(w, "</main>")
					return err
				}))
			})
			resp.AddHook(func(_ context.Context, cur *ui.Response) error {
				cur.WithHeader("X-Hook", "ran")
				return nil
			})
			return resp, nil
		}
	}

	handler := ui.Handle(func(r *http.Request) (*ui.Response, error) {
		if r.URL.Path == "/fail" {
			return ui.NewResponse(200, ui.Fragment(templ.ComponentFunc(func(context.Context, io.Writer) error {
				return errors.New("render boom")
			}))), nil
		}
		return ui.NewResponse(http.StatusCreated, ui.Text("<full>")).
			WithFragment(ui.Text("<partial>")), nil
	}, wrapLayout)

	// Full request renders wrapped full Content and applies middleware/hook headers.
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/items", nil))
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201", rec.Code)
	}
	if rec.Body.String() != "<main>&lt;full&gt;</main>" {
		t.Fatalf("body = %q", rec.Body.String())
	}
	if rec.Header().Get("X-Wrapped") != "yes" || rec.Header().Get("X-Hook") != "ran" {
		t.Fatalf("missing middleware headers: %v", rec.Header())
	}
	if !strings.Contains(strings.ToLower(strings.Join(rec.Header().Values("Vary"), ",")), "hx-request") {
		t.Fatalf("expected HX-Request Vary header, got %v", rec.Header().Values("Vary"))
	}

	// htmx partial request selects Fragment (bypassing layout wrapper) and preserves status.
	reqPartial := httptest.NewRequest(http.MethodGet, "/items", nil)
	reqPartial.Header.Set("HX-Request", "true")
	reqPartial.Header.Set("HX-Request-Type", "partial")
	recPartial := httptest.NewRecorder()
	handler.ServeHTTP(recPartial, reqPartial)
	if recPartial.Code != http.StatusCreated || recPartial.Body.String() != "&lt;partial&gt;" {
		t.Fatalf("partial response: code=%d body=%q", recPartial.Code, recPartial.Body.String())
	}

	// Render failure in buffered mode does not commit partial bytes or middleware headers.
	recFail := httptest.NewRecorder()
	handler.ServeHTTP(recFail, httptest.NewRequest(http.MethodGet, "/fail", nil))
	if recFail.Code != http.StatusInternalServerError {
		t.Fatalf("failed render status = %d, want 500", recFail.Code)
	}
	if recFail.Header().Get("X-Wrapped") != "" {
		t.Fatalf("buffered render error leaked deferred header X-Wrapped")
	}
}

func TestDeferredResponseStreamedMode(t *testing.T) {
	t.Parallel()
	resp := ui.NewResponse(http.StatusOK, ui.Group(ui.Text("chunk-1|"), ui.Text("chunk-2"))).
		WithHeader("X-Mode", "stream").
		WithStream()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/stream", nil)
	if err := resp.WriteTo(rec, req); err != nil {
		t.Fatalf("stream WriteTo: %v", err)
	}
	if rec.Code != http.StatusOK || rec.Body.String() != "chunk-1|chunk-2" {
		t.Fatalf("streamed output: code=%d body=%q", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("X-Accel-Buffering") != "no" || rec.Header().Get("X-Mode") != "stream" {
		t.Fatalf("streamed headers: %v", rec.Header())
	}

	// Streamed render error reports ui.Committed(err) == true.
	failResp := ui.NewResponse(http.StatusOK, ui.Fragment(templ.ComponentFunc(func(_ context.Context, w io.Writer) error {
		_, _ = io.WriteString(w, "partial")
		return errors.New("mid-stream failure")
	}))).WithStream()
	rec2 := httptest.NewRecorder()
	err := failResp.WriteTo(rec2, req)
	if err == nil || !ui.Committed(err) {
		t.Fatalf("expected committed error from streamed failure, got %v", err)
	}
}

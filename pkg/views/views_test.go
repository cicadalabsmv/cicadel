package views_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/alexedwards/scs/v2/memstore"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/flash"
	"github.com/cicadalabsmv/cicadel/pkg/forms/model"
	"github.com/cicadalabsmv/cicadel/pkg/paginate"
	"github.com/cicadalabsmv/cicadel/pkg/response"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"github.com/cicadalabsmv/cicadel/pkg/views"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type note struct {
	ID      int64
	OwnerID int64
	Title   string
	Body    string
	Locked  bool
	Version int64
}

func (note) TableName() string { return "views_test_notes" }

func offlineDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(
		postgres.New(postgres.Config{DSN: "host=localhost user=unused dbname=unused", PreferSimpleProtocol: true}),
		&gorm.Config{DisableAutomaticPing: true, Logger: logger.Default.LogMode(logger.Silent)},
	)
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func integrationDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("CICADEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires PostgreSQL: CICADEL_TEST_DATABASE_URL")
	}
	s := settings.Defaults()
	s.DatabaseURL = dsn
	db, err := database.Open(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close() })

	ddl := `DROP TABLE IF EXISTS views_test_notes, views_test_audits;
	CREATE TABLE views_test_notes (
		id BIGSERIAL PRIMARY KEY,
		owner_id BIGINT NOT NULL,
		title TEXT NOT NULL UNIQUE,
		body TEXT NOT NULL DEFAULT '',
		locked BOOLEAN NOT NULL DEFAULT FALSE,
		version BIGINT NOT NULL DEFAULT 1
	);
	CREATE TABLE views_test_audits (
		id BIGSERIAL PRIMARY KEY,
		note_id BIGINT NOT NULL,
		action TEXT NOT NULL
	);`
	if err := db.Exec(ddl).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Exec("DROP TABLE IF EXISTS views_test_notes, views_test_audits") })
	return db
}

func ownerFromHeader(r *http.Request) int64 {
	n, _ := strconv.ParseInt(r.Header.Get("X-Owner"), 10, 64)
	return n
}

func ownerScope(r *http.Request, db *gorm.DB) *gorm.DB {
	return db.Where("owner_id = ?", ownerFromHeader(r))
}

func TestConfigValidation(t *testing.T) {
	db := offlineDB(t)
	noopScope := func(_ *http.Request, q *gorm.DB) *gorm.DB { return q }
	allowReq := func(*http.Request) bool { return true }
	allowObj := func(*http.Request, *note) bool { return true }
	urlFn := func(*http.Request, *note) string { return "/notes" }
	formCfg := model.Config[note]{
		VersionField: "Version",
		Fields:       []model.Field{{Name: "Title", Required: true}, {Name: "Body"}},
	}

	if _, err := views.List[note](views.ListConfig[note]{}); err == nil {
		t.Fatal("List accepted empty config")
	}
	if _, err := views.List[note](views.ListConfig[note]{
		DB: db, Scope: noopScope, Authorize: allowReq,
		Pagination: paginate.Options{PerPage: -1},
		Render:     func(http.ResponseWriter, *http.Request, paginate.Page[note]) error { return nil },
	}); err == nil {
		t.Fatal("List accepted invalid pagination options")
	}
	if _, err := views.Detail[*note](views.DetailConfig[*note]{
		DB: db, Scope: noopScope,
		Authorize: func(*http.Request, **note) bool { return true },
		Render:    func(http.ResponseWriter, *http.Request, **note) error { return nil },
	}); err == nil {
		t.Fatal("Detail accepted pointer model")
	}
	if _, err := views.Create[note](views.CreateConfig[note]{
		DB: db, Form: formCfg, Authorize: allowObj, SuccessURL: urlFn,
	}); err == nil {
		t.Fatal("Create accepted missing Render")
	}
	if _, err := views.Update[note](views.UpdateConfig[note]{
		DB: db, Form: formCfg, Authorize: allowObj, SuccessURL: urlFn,
		Render: func(http.ResponseWriter, *http.Request, int, views.FormState[note]) error { return nil },
	}); err == nil {
		t.Fatal("Update accepted missing Scope")
	}
	if _, err := views.Delete[note](views.DeleteConfig[note]{
		DB: db, Scope: noopScope, Authorize: allowObj, SuccessURL: urlFn, VersionField: "Title",
	}); err == nil {
		t.Fatal("Delete accepted non-int64 VersionField")
	}
	if _, err := views.Delete[note](views.DeleteConfig[note]{
		DB: db, Scope: noopScope, Authorize: allowObj, SuccessURL: urlFn, FlashSuccess: strings.Repeat("a", flash.MaxBytes+1),
	}); err == nil {
		t.Fatal("Delete accepted oversized FlashSuccess")
	}
}

func TestPostgresCRUDViews(t *testing.T) {
	db := integrationDB(t)

	// Seed initial notes for owner 1 and owner 2.
	initial := []note{
		{OwnerID: 1, Title: "alpha", Body: "first", Version: 1},
		{OwnerID: 1, Title: "bravo", Body: "second", Version: 1},
		{OwnerID: 1, Title: "charlie", Body: "third", Version: 1},
		{OwnerID: 1, Title: "locked-note", Body: "restricted", Locked: true, Version: 1},
		{OwnerID: 2, Title: "other-owner", Body: "secret", Version: 1},
	}
	if err := db.Create(&initial).Error; err != nil {
		t.Fatal(err)
	}
	alphaID := initial[0].ID
	lockedID := initial[3].ID
	otherID := initial[4].ID

	sessions := security.NewSessions(memstore.NewWithCleanupInterval(0), false)
	messages := flash.New(sessions)

	type formJSON struct {
		ID       int64             `json:"id"`
		Title    string            `json:"title"`
		Values   url.Values        `json:"values"`
		Errors   map[string]string `json:"errors"`
		Conflict bool              `json:"conflict"`
		Version  string            `json:"version"`
	}

	renderForm := func(w http.ResponseWriter, _ *http.Request, status int, state views.FormState[note]) error {
		payload := formJSON{
			Values:   state.Values,
			Errors:   state.Errors,
			Conflict: state.Conflict,
			Version:  state.Version,
		}
		if state.Object != nil {
			payload.ID = state.Object.ID
			payload.Title = state.Object.Title
		}
		return response.JSON(w, status, payload)
	}

	listBase := db.Where("id > ?", 0)
	original := listBase.Statement.Context
	t.Cleanup(func() {
		if st := listBase.Statement; st.Context != original || st.Model != nil || st.Dest != nil || len(st.Clauses) != 1 {
			t.Error("list mutated the view's base query")
		}
	})
	listHandler, err := views.List[note](views.ListConfig[note]{
		DB:         listBase,
		Scope:      ownerScope,
		Authorize:  func(r *http.Request) bool { return ownerFromHeader(r) > 0 },
		OrderBy:    "title ASC",
		Pagination: paginate.Options{PerPage: 2, MaxPerPage: 10},
		Render: func(w http.ResponseWriter, r *http.Request, page paginate.Page[note]) error {
			pending, _ := flash.From(r.Context()).Pop(r.Context())
			return response.JSON(w, http.StatusOK, map[string]any{
				"items": page.Items,
				"total": page.Total,
				"page":  page.Number,
				"pages": page.Pages,
				"flash": pending,
			})
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	detailHandler, err := views.Detail[note](views.DetailConfig[note]{
		DB:        db,
		Scope:     ownerScope,
		Authorize: func(r *http.Request, n *note) bool { return ownerFromHeader(r) > 0 && !n.Locked },
		Render: func(w http.ResponseWriter, _ *http.Request, n *note) error {
			return response.JSON(w, http.StatusOK, n)
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	formCfg := model.Config[note]{
		VersionField: "Version",
		Fields: []model.Field{
			{Name: "Title", Required: true, MaxRunes: 40},
			{Name: "Body", MaxRunes: 200},
		},
	}

	var forceUnsafeRedirect atomic.Bool
	createHandler, err := views.Create[note](views.CreateConfig[note]{
		DB:   db,
		Form: formCfg,
		Authorize: func(r *http.Request, n *note) bool {
			if ownerFromHeader(r) <= 0 {
				return false
			}
			// Reject forbidden title inside BeforeSave authorization check.
			return n.Title != "forbidden-title"
		},
		Seed: func(r *http.Request) note {
			return note{OwnerID: ownerFromHeader(r), Body: "default-body"}
		},
		SuccessURL: func(_ *http.Request, n *note) string {
			if forceUnsafeRedirect.Load() {
				return "https://evil.example/steal"
			}
			return fmt.Sprintf("/notes/%d", n.ID)
		},
		FlashSuccess: "Note created.",
		Render:       renderForm,
	})
	if err != nil {
		t.Fatal(err)
	}

	var denyLockedCountdown atomic.Int32
	updateHandler, err := views.Update[note](views.UpdateConfig[note]{
		DB:    db,
		Scope: ownerScope,
		Form:  formCfg,
		Authorize: func(r *http.Request, n *note) bool {
			if ownerFromHeader(r) <= 0 || n.Locked {
				return false
			}
			if n.Title == "forbidden-update" {
				return false
			}
			if c := denyLockedCountdown.Load(); c > 0 {
				// Simulate TOCTOU: first check (loaded) passes (2->1), second check (locked) denies (1->0).
				return denyLockedCountdown.Add(-1) > 0
			}
			return true
		},
		SuccessURL: func(_ *http.Request, _ *note) string {
			if forceUnsafeRedirect.Load() {
				return "//evil.example/phish"
			}
			return "/notes"
		},
		FlashSuccess: "Note updated.",
		Render:       renderForm,
	})
	if err != nil {
		t.Fatal(err)
	}

	var failBeforeDelete atomic.Bool
	deleteHandler, err := views.Delete[note](views.DeleteConfig[note]{
		DB:           db,
		Scope:        ownerScope,
		VersionField: "Version",
		Authorize:    func(r *http.Request, n *note) bool { return ownerFromHeader(r) > 0 && !n.Locked },
		BeforeDelete: func(ctx context.Context, tx *gorm.DB, n *note) error {
			if err := tx.Exec("INSERT INTO views_test_audits(note_id, action) VALUES (?, ?)", n.ID, "delete").Error; err != nil {
				return err
			}
			if failBeforeDelete.Load() {
				return errors.New("audit hook failed")
			}
			return nil
		},
		SuccessURL: func(_ *http.Request, _ *note) string {
			if forceUnsafeRedirect.Load() {
				return "/\t/evil.example"
			}
			return "/notes"
		},
		FlashSuccess: "Note deleted.",
	})
	if err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	mux.Handle("/notes", listHandler)
	mux.Handle("/notes/new", createHandler)
	mux.Handle("/notes/{id}", detailHandler)
	mux.Handle("/notes/{id}/edit", updateHandler)
	mux.Handle("/notes/{id}/delete", deleteHandler)

	server := httptest.NewServer(messages.Middleware(mux))
	defer server.Close()

	jar, _ := cookiejar.New(nil)
	noFollow := &http.Client{
		Jar: jar,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	do := func(t *testing.T, method, path string, owner int64, body io.Reader, contentType string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, server.URL+path, body)
		if err != nil {
			t.Fatal(err)
		}
		if owner > 0 {
			req.Header.Set("X-Owner", strconv.FormatInt(owner, 10))
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		res, err := noFollow.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}

	postForm := func(t *testing.T, path string, owner int64, values url.Values) *http.Response {
		t.Helper()
		return do(t, http.MethodPost, path, owner, strings.NewReader(values.Encode()), "application/x-www-form-urlencoded")
	}

	t.Run("List pagination, scope isolation, 400, 403, 404, 405", func(t *testing.T) {
		res := do(t, http.MethodGet, "/notes?page=1", 1, nil, "")
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("status=%d", res.StatusCode)
		}
		var body struct {
			Items []note `json:"items"`
			Total int64  `json:"total"`
			Pages int    `json:"pages"`
		}
		if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body.Total != 4 || body.Pages != 2 || len(body.Items) != 2 || body.Items[0].Title != "alpha" || body.Items[1].Title != "bravo" {
			t.Fatalf("unexpected page 1: %+v", body)
		}

		// Owner 2 only sees their own note.
		res2 := do(t, http.MethodGet, "/notes", 2, nil, "")
		defer res2.Body.Close()
		var body2 struct {
			Items []note `json:"items"`
			Total int64  `json:"total"`
		}
		json.NewDecoder(res2.Body).Decode(&body2)
		if body2.Total != 1 || len(body2.Items) != 1 || body2.Items[0].Title != "other-owner" {
			t.Fatalf("scope leak for owner 2: %+v", body2)
		}

		// 400 invalid page, 404 out-of-range page, 403 unauthorized, 405 POST.
		for _, tc := range []struct {
			method, path string
			owner        int64
			want         int
		}{
			{http.MethodGet, "/notes?page=0", 1, http.StatusBadRequest},
			{http.MethodGet, "/notes?page=abc", 1, http.StatusBadRequest},
			{http.MethodGet, "/notes?page=99", 1, http.StatusNotFound},
			{http.MethodGet, "/notes", 0, http.StatusForbidden},
			{http.MethodPost, "/notes", 1, http.StatusMethodNotAllowed},
		} {
			r := do(t, tc.method, tc.path, tc.owner, nil, "")
			r.Body.Close()
			if r.StatusCode != tc.want {
				t.Fatalf("%s %s owner=%d: status=%d want=%d", tc.method, tc.path, tc.owner, r.StatusCode, tc.want)
			}
		}
	})

	t.Run("Detail scope isolation, 200, 403, 404, 405", func(t *testing.T) {
		res := do(t, http.MethodGet, fmt.Sprintf("/notes/%d", alphaID), 1, nil, "")
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("status=%d", res.StatusCode)
		}
		var got note
		json.NewDecoder(res.Body).Decode(&got)
		if got.ID != alphaID || got.Title != "alpha" {
			t.Fatalf("unexpected detail: %+v", got)
		}

		for _, tc := range []struct {
			method, path string
			owner        int64
			want         int
		}{
			// Cross-owner hidden as 404 by Scope.
			{http.MethodGet, fmt.Sprintf("/notes/%d", otherID), 1, http.StatusNotFound},
			// Non-existent ID.
			{http.MethodGet, "/notes/999999", 1, http.StatusNotFound},
			// Malformed ID.
			{http.MethodGet, "/notes/not-an-id", 1, http.StatusNotFound},
			// Object-level Authorize denied (locked note).
			{http.MethodGet, fmt.Sprintf("/notes/%d", lockedID), 1, http.StatusForbidden},
			// Method not allowed.
			{http.MethodPost, fmt.Sprintf("/notes/%d", alphaID), 1, http.StatusMethodNotAllowed},
		} {
			r := do(t, tc.method, tc.path, tc.owner, nil, "")
			r.Body.Close()
			if r.StatusCode != tc.want {
				t.Fatalf("%s %s: status=%d want=%d", tc.method, tc.path, r.StatusCode, tc.want)
			}
		}
	})

	t.Run("Create GET, 422, 403 pre and BeforeSave, 400, 303 + flash, unsafe redirect", func(t *testing.T) {
		// GET renders seed defaults.
		res := do(t, http.MethodGet, "/notes/new", 1, nil, "")
		var initState formJSON
		json.NewDecoder(res.Body).Decode(&initState)
		res.Body.Close()
		if res.StatusCode != http.StatusOK || initState.Values.Get("body") != "default-body" {
			t.Fatalf("GET create: status=%d state=%+v", res.StatusCode, initState)
		}

		// Pre-check 403.
		r := do(t, http.MethodGet, "/notes/new", 0, nil, "")
		r.Body.Close()
		if r.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403, got %d", r.StatusCode)
		}

		// 405 PUT.
		r = do(t, http.MethodPut, "/notes/new", 1, nil, "")
		r.Body.Close()
		if r.StatusCode != http.StatusMethodNotAllowed {
			t.Fatalf("expected 405, got %d", r.StatusCode)
		}

		// 400 malformed form body.
		r = do(t, http.MethodPost, "/notes/new", 1, strings.NewReader("title=%ZZ"), "application/x-www-form-urlencoded")
		r.Body.Close()
		if r.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d", r.StatusCode)
		}

		// 422 missing required title.
		r = postForm(t, "/notes/new", 1, url.Values{"body": {"kept"}})
		var valState formJSON
		json.NewDecoder(r.Body).Decode(&valState)
		r.Body.Close()
		if r.StatusCode != http.StatusUnprocessableEntity || valState.Errors["title"] == "" || valState.Values.Get("body") != "kept" {
			t.Fatalf("expected 422 with errors and values: status=%d state=%+v", r.StatusCode, valState)
		}

		// 403 on proposed object inside BeforeSave -> not persisted.
		r = postForm(t, "/notes/new", 1, url.Values{"title": {"forbidden-title"}, "body": {"nope"}})
		r.Body.Close()
		if r.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403 from BeforeSave auth, got %d", r.StatusCode)
		}
		var count int64
		db.Model(&note{}).Where("title = ?", "forbidden-title").Count(&count)
		if count != 0 {
			t.Fatal("forbidden note was persisted")
		}

		// Successful POST -> 303 + flash stored in session.
		r = postForm(t, "/notes/new", 1, url.Values{"title": {"delta"}, "body": {"created-body"}})
		loc := r.Header.Get("Location")
		r.Body.Close()
		if r.StatusCode != http.StatusSeeOther || !strings.HasPrefix(loc, "/notes/") {
			t.Fatalf("expected 303 to /notes/<id>, got status=%d loc=%q", r.StatusCode, loc)
		}

		// Follow to /notes to verify flash message round-trip (shown once, then cleared).
		listRes := do(t, http.MethodGet, "/notes", 1, nil, "")
		var listPayload struct {
			Flash []flash.Message `json:"flash"`
		}
		json.NewDecoder(listRes.Body).Decode(&listPayload)
		listRes.Body.Close()
		if len(listPayload.Flash) != 1 || listPayload.Flash[0].Level != flash.Success || listPayload.Flash[0].Text != "Note created." {
			t.Fatalf("flash round-trip failed: %+v", listPayload.Flash)
		}

		// Unsafe redirect target must never emit an external Location header.
		forceUnsafeRedirect.Store(true)
		defer forceUnsafeRedirect.Store(false)
		r = postForm(t, "/notes/new", 1, url.Values{"title": {"unsafe-redir-note"}, "body": {"x"}})
		unsafeLoc := r.Header.Get("Location")
		r.Body.Close()
		if r.StatusCode != http.StatusInternalServerError || unsafeLoc != "" {
			t.Fatalf("unsafe redirect allowed: status=%d loc=%q", r.StatusCode, unsafeLoc)
		}
	})

	t.Run("Update GET, 409 conflict, 422, 403 (loaded/locked/proposed), 404, 303 + flash", func(t *testing.T) {
		// GET loads current values and version.
		res := do(t, http.MethodGet, fmt.Sprintf("/notes/%d/edit", alphaID), 1, nil, "")
		var state formJSON
		json.NewDecoder(res.Body).Decode(&state)
		res.Body.Close()
		if res.StatusCode != http.StatusOK || state.Values.Get("title") != "alpha" || state.Version != "1" {
			t.Fatalf("GET update: status=%d state=%+v", res.StatusCode, state)
		}

		// Scope isolation -> 404.
		r := do(t, http.MethodGet, fmt.Sprintf("/notes/%d/edit", otherID), 1, nil, "")
		r.Body.Close()
		if r.StatusCode != http.StatusNotFound {
			t.Fatalf("cross-owner update status=%d want 404", r.StatusCode)
		}

		// Loaded Authorize denied -> 403.
		r = do(t, http.MethodGet, fmt.Sprintf("/notes/%d/edit", lockedID), 1, nil, "")
		r.Body.Close()
		if r.StatusCode != http.StatusForbidden {
			t.Fatalf("locked note update status=%d want 403", r.StatusCode)
		}

		// Missing _version -> 422.
		r = postForm(t, fmt.Sprintf("/notes/%d/edit", alphaID), 1, url.Values{"title": {"alpha-v2"}})
		var vState formJSON
		json.NewDecoder(r.Body).Decode(&vState)
		r.Body.Close()
		if r.StatusCode != http.StatusUnprocessableEntity || vState.Errors["_version"] == "" {
			t.Fatalf("missing version: status=%d state=%+v", r.StatusCode, vState)
		}

		// Proposed Authorize denied inside BeforeSave -> 403 and unchanged in DB.
		r = postForm(t, fmt.Sprintf("/notes/%d/edit", alphaID), 1, url.Values{"title": {"forbidden-update"}, "_version": {"1"}})
		r.Body.Close()
		if r.StatusCode != http.StatusForbidden {
			t.Fatalf("proposed auth deny: status=%d want 403", r.StatusCode)
		}

		// Locked-row TOCTOU Authorize denied -> 403 and unchanged in DB.
		denyLockedCountdown.Store(2)
		r = postForm(t, fmt.Sprintf("/notes/%d/edit", alphaID), 1, url.Values{"title": {"toctou-change"}, "_version": {"1"}})
		r.Body.Close()
		denyLockedCountdown.Store(0)
		if r.StatusCode != http.StatusForbidden {
			t.Fatalf("locked-row auth deny: status=%d want 403", r.StatusCode)
		}

		// Valid POST updates row (version 1 -> 2) and sets flash + 303.
		r = postForm(t, fmt.Sprintf("/notes/%d/edit", alphaID), 1, url.Values{"title": {"alpha-v2"}, "body": {"edited"}, "_version": {"1"}})
		loc := r.Header.Get("Location")
		r.Body.Close()
		if r.StatusCode != http.StatusSeeOther || loc != "/notes" {
			t.Fatalf("valid update: status=%d loc=%q", r.StatusCode, loc)
		}

		// Verify flash round-trip.
		listRes := do(t, http.MethodGet, "/notes", 1, nil, "")
		var lp struct {
			Flash []flash.Message `json:"flash"`
		}
		json.NewDecoder(listRes.Body).Decode(&lp)
		listRes.Body.Close()
		if len(lp.Flash) != 1 || lp.Flash[0].Text != "Note updated." {
			t.Fatalf("update flash missing: %+v", lp.Flash)
		}

		// Stale _version=1 now conflicts -> 409 with Conflict=true!
		r = postForm(t, fmt.Sprintf("/notes/%d/edit", alphaID), 1, url.Values{"title": {"stale-write"}, "_version": {"1"}})
		var cState formJSON
		json.NewDecoder(r.Body).Decode(&cState)
		r.Body.Close()
		if r.StatusCode != http.StatusConflict || !cState.Conflict || cState.Version != "1" {
			t.Fatalf("expected 409 conflict: status=%d state=%+v", r.StatusCode, cState)
		}

		// Concurrent updates racing on version 2: exactly one 303 and one 409.
		var wg sync.WaitGroup
		statuses := make([]int, 2)
		for i := range 2 {
			wg.Go(func() {
				req, _ := http.NewRequest(http.MethodPost, server.URL+fmt.Sprintf("/notes/%d/edit", alphaID), strings.NewReader(url.Values{
					"title":    {fmt.Sprintf("race-%d", i)},
					"_version": {"2"},
				}.Encode()))
				req.Header.Set("X-Owner", "1")
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				resp, err := (&http.Client{
					CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
				}).Do(req)
				if err != nil {
					t.Error(err)
					return
				}
				resp.Body.Close()
				statuses[i] = resp.StatusCode
			})
		}
		wg.Wait()
		if !((statuses[0] == 303 && statuses[1] == 409) || (statuses[0] == 409 && statuses[1] == 303)) {
			t.Fatalf("concurrent optimistic lock statuses = %v, want one 303 and one 409", statuses)
		}
	})

	t.Run("Delete 405, 404, 403, 409, 422, BeforeDelete rollback, 303 + flash, unsafe redirect", func(t *testing.T) {
		targetID := initial[1].ID // "bravo", version 1

		// GET -> 405 with Allow: POST.
		r := do(t, http.MethodGet, fmt.Sprintf("/notes/%d/delete", targetID), 1, nil, "")
		allow := r.Header.Get("Allow")
		r.Body.Close()
		if r.StatusCode != http.StatusMethodNotAllowed || allow != http.MethodPost {
			t.Fatalf("GET delete: status=%d allow=%q", r.StatusCode, allow)
		}

		// Cross-owner -> 404.
		r = postForm(t, fmt.Sprintf("/notes/%d/delete", otherID), 1, url.Values{"_version": {"1"}})
		r.Body.Close()
		if r.StatusCode != http.StatusNotFound {
			t.Fatalf("cross-owner delete: status=%d want 404", r.StatusCode)
		}

		// Locked note Authorize denied -> 403.
		r = postForm(t, fmt.Sprintf("/notes/%d/delete", lockedID), 1, url.Values{"_version": {"1"}})
		r.Body.Close()
		if r.StatusCode != http.StatusForbidden {
			t.Fatalf("locked delete: status=%d want 403", r.StatusCode)
		}

		// Missing _version -> 422.
		r = postForm(t, fmt.Sprintf("/notes/%d/delete", targetID), 1, url.Values{})
		r.Body.Close()
		if r.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("missing version delete: status=%d want 422", r.StatusCode)
		}

		// Stale _version -> 409.
		r = postForm(t, fmt.Sprintf("/notes/%d/delete", targetID), 1, url.Values{"_version": {"99"}})
		r.Body.Close()
		if r.StatusCode != http.StatusConflict {
			t.Fatalf("stale version delete: status=%d want 409", r.StatusCode)
		}

		// BeforeDelete failure rolls back both audit insert and deletion!
		failBeforeDelete.Store(true)
		r = postForm(t, fmt.Sprintf("/notes/%d/delete", targetID), 1, url.Values{"_version": {"1"}})
		r.Body.Close()
		failBeforeDelete.Store(false)
		if r.StatusCode != http.StatusInternalServerError {
			t.Fatalf("BeforeDelete failure: status=%d want 500", r.StatusCode)
		}
		var stillThere, auditCount int64
		db.Model(&note{}).Where("id = ?", targetID).Count(&stillThere)
		db.Table("views_test_audits").Where("note_id = ?", targetID).Count(&auditCount)
		if stillThere != 1 || auditCount != 0 {
			t.Fatalf("BeforeDelete did not roll back: note=%d audits=%d", stillThere, auditCount)
		}

		// Successful delete commits audit + deletes row + flashes + 303 redirect.
		r = postForm(t, fmt.Sprintf("/notes/%d/delete", targetID), 1, url.Values{"_version": {"1"}})
		loc := r.Header.Get("Location")
		r.Body.Close()
		if r.StatusCode != http.StatusSeeOther || loc != "/notes" {
			t.Fatalf("valid delete: status=%d loc=%q", r.StatusCode, loc)
		}
		db.Model(&note{}).Where("id = ?", targetID).Count(&stillThere)
		db.Table("views_test_audits").Where("note_id = ?", targetID).Count(&auditCount)
		if stillThere != 0 || auditCount != 1 {
			t.Fatalf("delete did not commit atomically: note=%d audits=%d", stillThere, auditCount)
		}

		// Flash round-trip after delete.
		listRes := do(t, http.MethodGet, "/notes", 1, nil, "")
		var lp struct {
			Flash []flash.Message `json:"flash"`
		}
		json.NewDecoder(listRes.Body).Decode(&lp)
		listRes.Body.Close()
		if len(lp.Flash) != 1 || lp.Flash[0].Text != "Note deleted." {
			t.Fatalf("delete flash missing: %+v", lp.Flash)
		}

		// Unsafe redirect target on delete never redirects externally.
		charlieID := initial[2].ID
		forceUnsafeRedirect.Store(true)
		defer forceUnsafeRedirect.Store(false)
		r = postForm(t, fmt.Sprintf("/notes/%d/delete", charlieID), 1, url.Values{"_version": {"1"}})
		unsafeLoc := r.Header.Get("Location")
		r.Body.Close()
		if r.StatusCode != http.StatusInternalServerError || unsafeLoc != "" {
			t.Fatalf("unsafe delete redirect allowed: status=%d loc=%q", r.StatusCode, unsafeLoc)
		}
	})
}

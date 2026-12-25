package apptest

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/observability"
	"gorm.io/gorm"
)

// CRUDSpec configures AssertCRUD for testing a full HTML CRUD resource.
type CRUDSpec struct {
	// BasePath is the resource prefix (for example "/tasks/" or "/tasks").
	BasePath string
	// ListPath overrides the GET list path. Defaults to BasePath.
	ListPath string
	// AnonClient, if non-nil, verifies that unauthenticated requests redirect
	// to a login page or return 401/403.
	AnonClient *Client
	// UnauthorizedClient, if non-nil, verifies that an authenticated user
	// without permission receives 403 (or 404 on scoped detail/edit routes).
	UnauthorizedClient *Client
	// Client is the authorized client used to exercise the full lifecycle.
	Client *Client
	// CreateForm holds valid form values for creating a record.
	CreateForm url.Values
	// UpdateForm holds valid form values for updating the created record.
	UpdateForm url.Values
	// InvalidForm, if non-empty, is posted to CreatePath to verify a 422
	// validation response.
	InvalidForm url.Values
	// ExpectCreatedText, if non-empty, is asserted to appear in the detail page
	// after creation.
	ExpectCreatedText string
	// ExpectUpdatedText, if non-empty, is asserted to appear in the detail page
	// after update.
	ExpectUpdatedText string
	// CheckOptimisticLock, when true, resubmits the pre-update _version token
	// to verify a 409 Conflict response.
	CheckOptimisticLock bool
	// ExtractID extracts the created record ID from the POST create response.
	// When nil, AssertCRUD parses the ID from the Location redirect header.
	ExtractID func(resp *Response) string
	// CreatePath overrides the create form path. Defaults to <BasePath>/new.
	CreatePath string
	// DetailPath overrides the detail path for an ID. Defaults to <BasePath>/<id>.
	DetailPath func(id string) string
	// EditPath overrides the edit path for an ID. Defaults to <BasePath>/<id>/edit.
	EditPath func(id string) string
	// DeletePath overrides the delete path for an ID. Defaults to <BasePath>/<id>/delete.
	DeletePath func(id string) string
	// MaxQueries, when > 0 and QueryStats, Queries, DB (with postgres.Capture),
	// or a ProjectHarness client is available, asserts each list/detail GET
	// executes at most MaxQueries GORM queries.
	MaxQueries int
	// QueryStats optionally supplies a query stats recorder for MaxQueries.
	QueryStats *observability.QueryStats
	// Queries optionally supplies a postgres.Capture recorder for MaxQueries.
	Queries *postgres.Queries
	// DB optionally supplies a GORM handle whose logger is checked for
	// *postgres.Queries when Queries is nil.
	DB *gorm.DB
}

// AssertCRUD exercises the full security and CRUD lifecycle of a web resource:
// unauthenticated rejection, unauthorized 403, CSRF rejection without token,
// list 200, create GET 200, optional invalid-form 422, create POST -> 303,
// detail 200 containing ExpectCreatedText, edit GET 200, update POST -> 303,
// optional optimistic-lock 409, delete POST -> 303, and 404 on missing ID.
func AssertCRUD(t testing.TB, spec CRUDSpec) {
	t.Helper()
	if spec.Client == nil {
		t.Fatal("apptest.AssertCRUD: Client is required")
	}
	if spec.BasePath == "" {
		t.Fatal("apptest.AssertCRUD: BasePath is required")
	}
	if spec.CreateForm == nil {
		t.Fatal("apptest.AssertCRUD: CreateForm is required")
	}
	if spec.UpdateForm == nil {
		t.Fatal("apptest.AssertCRUD: UpdateForm is required")
	}

	base := strings.TrimRight(spec.BasePath, "/")
	listPath := spec.ListPath
	if listPath == "" {
		listPath = spec.BasePath
	}
	createPath := spec.CreatePath
	if createPath == "" {
		createPath = base + "/new"
	}
	detailPath := spec.DetailPath
	if detailPath == nil {
		detailPath = func(id string) string { return base + "/" + id }
	}
	editPath := spec.EditPath
	if editPath == nil {
		editPath = func(id string) string { return base + "/" + id + "/edit" }
	}
	deletePath := spec.DeletePath
	if deletePath == nil {
		deletePath = func(id string) string { return base + "/" + id + "/delete" }
	}

	// 1. Unauthenticated checks.
	if spec.AnonClient != nil {
		assertUnauthRejected(t, spec.AnonClient.Get(t, listPath))
		assertUnauthRejected(t, spec.AnonClient.Get(t, createPath))
		assertUnauthRejected(t, spec.AnonClient.PostForm(t, createPath, cloneFormWithoutCSRF(spec.CreateForm)))
	}

	// 2. Unauthorized authenticated user checks.
	if spec.UnauthorizedClient != nil {
		spec.UnauthorizedClient.Get(t, listPath).Status(t, http.StatusForbidden)
		spec.UnauthorizedClient.Get(t, createPath).Status(t, http.StatusForbidden)
		spec.UnauthorizedClient.PostForm(t, createPath, cloneFormWithoutCSRF(spec.CreateForm)).Status(t, http.StatusForbidden)
	}

	// 3. CSRF rejection on raw POST without token.
	spec.Client.PostForm(t, createPath, cloneFormWithoutCSRF(spec.CreateForm)).Status(t, http.StatusForbidden)

	// 4. Empty list 200 (with optional query budget).
	checkQueryBudget(t, spec, "GET "+listPath, func() {
		spec.Client.Get(t, listPath).Status(t, http.StatusOK)
	})

	// 5. Create GET 200.
	spec.Client.Get(t, createPath).Status(t, http.StatusOK)

	// 6. Optional invalid form 422 validation re-render.
	if len(spec.InvalidForm) > 0 {
		spec.Client.SubmitForm(t, createPath, createPath, spec.InvalidForm).Status(t, http.StatusUnprocessableEntity)
	}

	// 7. Create POST -> 303 redirect.
	createResp := spec.Client.SubmitForm(t, createPath, createPath, spec.CreateForm).Status(t, http.StatusSeeOther)
	var id string
	if spec.ExtractID != nil {
		id = spec.ExtractID(createResp)
	} else {
		id = extractCreatedID(t, base, createResp)
	}
	if id == "" {
		t.Fatalf("apptest.AssertCRUD: extracted empty ID from create response")
	}

	detailURL := detailPath(id)
	editURL := editPath(id)
	deleteURL := deletePath(id)

	// 8. Detail 200 containing created text (and query budget check).
	var detailResp *Response
	checkQueryBudget(t, spec, "GET "+detailURL, func() {
		detailResp = spec.Client.Get(t, detailURL).Status(t, http.StatusOK)
	})
	if spec.ExpectCreatedText != "" {
		detailResp.Contains(t, spec.ExpectCreatedText)
	}
	// List 200 after create (with optional query budget).
	checkQueryBudget(t, spec, "GET "+listPath, func() {
		spec.Client.Get(t, listPath).Status(t, http.StatusOK)
	})

	// Verify anon / unauthorized cannot read the created detail or edit pages.
	if spec.AnonClient != nil {
		assertUnauthRejected(t, spec.AnonClient.Get(t, detailURL))
		assertUnauthRejected(t, spec.AnonClient.Get(t, editURL))
	}
	if spec.UnauthorizedClient != nil {
		assertForbiddenOrNotFound(t, spec.UnauthorizedClient.Get(t, detailURL))
		assertForbiddenOrNotFound(t, spec.UnauthorizedClient.Get(t, editURL))
	}

	// 9. Edit GET 200 + POST -> 303 + optional stale _version 409.
	editResp := spec.Client.Get(t, editURL).Status(t, http.StatusOK)
	editCSRF := findCSRFToken(editResp.Body)
	if editCSRF == "" {
		t.Fatalf("GET %s rendered no csrf_token field or X-CSRF-Token header", editURL)
	}
	editInfo := scanHTML(editResp.Body)
	staleVersion := editInfo.Inputs["_version"]

	// Raw POST to edit without CSRF must be rejected.
	spec.Client.PostForm(t, editURL, cloneFormWithoutCSRF(spec.UpdateForm)).Status(t, http.StatusForbidden)

	updateVals := cloneFormWithoutCSRF(spec.UpdateForm)
	updateVals.Set("csrf_token", editCSRF)
	if !updateVals.Has("_version") && staleVersion != "" {
		updateVals.Set("_version", staleVersion)
	}
	spec.Client.PostForm(t, editURL, updateVals).Status(t, http.StatusSeeOther)

	updatedDetail := spec.Client.Get(t, detailURL).Status(t, http.StatusOK)
	if spec.ExpectUpdatedText != "" {
		updatedDetail.Contains(t, spec.ExpectUpdatedText)
	}

	if spec.CheckOptimisticLock {
		if staleVersion == "" {
			t.Fatalf("apptest.AssertCRUD: CheckOptimisticLock enabled, but GET %s rendered no _version input", editURL)
		}
		freshCSRF := spec.Client.CSRFToken(t, editURL)
		staleVals := cloneFormWithoutCSRF(spec.UpdateForm)
		staleVals.Set("csrf_token", freshCSRF)
		staleVals.Set("_version", staleVersion)
		spec.Client.PostForm(t, editURL, staleVals).Status(t, http.StatusConflict)
	}

	// 10. Delete POST -> 303 redirect (with CSRF check first).
	spec.Client.PostForm(t, deleteURL, nil).Status(t, http.StatusForbidden)

	delVals := url.Values{}
	if getDel := spec.Client.Get(t, deleteURL); getDel.HTTP.StatusCode == http.StatusOK {
		delInfo := scanHTML(getDel.Body)
		csrf := findCSRFToken(getDel.Body)
		if csrf == "" {
			csrf = spec.Client.CSRFToken(t, detailURL)
		}
		delVals.Set("csrf_token", csrf)
		if v := delInfo.Inputs["_version"]; v != "" {
			delVals.Set("_version", v)
		}
	} else if editAfter := spec.Client.Get(t, editURL); editAfter.HTTP.StatusCode == http.StatusOK {
		csrf := findCSRFToken(editAfter.Body)
		if csrf == "" {
			csrf = spec.Client.CSRFToken(t, detailURL)
		}
		delVals.Set("csrf_token", csrf)
		if v := scanHTML(editAfter.Body).Inputs["_version"]; v != "" {
			delVals.Set("_version", v)
		}
	} else {
		delVals.Set("csrf_token", spec.Client.CSRFToken(t, detailURL))
	}
	spec.Client.PostForm(t, deleteURL, delVals).Status(t, http.StatusSeeOther)

	// 11. 404 on deleted and missing IDs.
	spec.Client.Get(t, detailURL).Status(t, http.StatusNotFound)
	spec.Client.Get(t, detailPath("999999")).Status(t, http.StatusNotFound)
}

func assertUnauthRejected(t testing.TB, res *Response) {
	t.Helper()
	code := res.HTTP.StatusCode
	if code == http.StatusUnauthorized || code == http.StatusForbidden {
		return
	}
	if code == http.StatusFound || code == http.StatusSeeOther {
		loc := strings.ToLower(res.HTTP.Header.Get("Location"))
		if strings.Contains(loc, "login") {
			return
		}
	}
	t.Errorf("%s %s (anonymous): status = %d (Location %q), want 401/403 or login redirect",
		res.HTTP.Request.Method, res.HTTP.Request.URL.Path, code, res.HTTP.Header.Get("Location"))
}

func assertForbiddenOrNotFound(t testing.TB, res *Response) {
	t.Helper()
	code := res.HTTP.StatusCode
	if code == http.StatusForbidden || code == http.StatusNotFound {
		return
	}
	t.Errorf("%s %s (unauthorized): status = %d, want 403 or 404",
		res.HTTP.Request.Method, res.HTTP.Request.URL.Path, code)
}

func cloneFormWithoutCSRF(values url.Values) url.Values {
	out := make(url.Values, len(values))
	for k, vals := range values {
		if k == "csrf_token" {
			continue
		}
		out[k] = append([]string(nil), vals...)
	}
	return out
}

func extractCreatedID(t testing.TB, base string, resp *Response) string {
	t.Helper()
	loc := resp.HTTP.Header.Get("Location")
	if loc == "" {
		t.Fatalf("apptest.AssertCRUD: create response missing Location header; set CRUDSpec.ExtractID")
	}
	u, err := url.Parse(loc)
	if err != nil {
		t.Fatalf("apptest.AssertCRUD: invalid create Location %q: %v", loc, err)
	}
	locPath := strings.TrimRight(u.Path, "/")
	trimmedBase := strings.TrimRight(base, "/")
	var rest string
	if trimmedBase != "" && strings.HasPrefix(locPath, trimmedBase+"/") {
		rest = strings.TrimPrefix(locPath, trimmedBase+"/")
	} else if trimmedBase == "" && strings.HasPrefix(locPath, "/") {
		rest = strings.TrimPrefix(locPath, "/")
	}
	id, _, _ := strings.Cut(rest, "/")
	if id == "" || id == "new" {
		t.Fatalf("apptest.AssertCRUD: cannot extract created ID from Location %q; set CRUDSpec.ExtractID", loc)
	}
	return id
}

func checkQueryBudget(t testing.TB, spec CRUDSpec, label string, fn func()) {
	t.Helper()
	if spec.MaxQueries <= 0 {
		fn()
		return
	}
	stats := spec.QueryStats
	if stats == nil && spec.Client != nil {
		stats = spec.Client.queryStats
	}
	queries := spec.Queries
	if queries == nil && spec.DB != nil {
		if q, ok := spec.DB.Logger.(*postgres.Queries); ok {
			queries = q
		}
	}
	var before int
	if stats != nil {
		before = stats.Snapshot().Count
	}
	if queries != nil {
		queries.Reset()
	}
	fn()
	if stats != nil {
		if got := stats.Snapshot().Count - before; got > spec.MaxQueries {
			t.Errorf("%s executed %d GORM queries, maximum %d", label, got, spec.MaxQueries)
		}
	}
	if queries != nil {
		if got := len(queries.Snapshot()); got > spec.MaxQueries {
			t.Errorf("%s executed %d GORM queries, maximum %d", label, got, spec.MaxQueries)
		}
	}
}

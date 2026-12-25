package codegenbench

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

func TestB2SaasManualVsResource(t *testing.T) {
	t.Parallel()
	variants := []struct {
		name        string
		build       func(B2Config) ([]urls.Route, error)
		checkHXPost bool
	}{
		{name: "Manual_v0.6.0", build: NewB2Manual, checkHXPost: false},
		{name: "Declarative_Resource", build: NewB2Resource, checkHXPost: true},
	}

	for _, v := range variants {
		t.Run(v.name, func(t *testing.T) {
			t.Parallel()
			db, stats := setupB2DB(t)
			h := buildBenchApp(t, db, stats, func(s *security.Sessions) ([]urls.Route, error) {
				return v.build(B2Config{
					DB:        db,
					CSRFToken: s.CSRFToken,
					UserID: func(r *http.Request) int64 {
						id, _ := s.Get(r.Context(), "uid").(int64)
						return id
					},
					TenantID: func(r *http.Request) int64 {
						tid, _ := s.Get(r.Context(), "tid").(int64)
						return tid
					},
					Role: func(r *http.Request) string {
						role, _ := s.Get(r.Context(), "role").(string)
						return role
					},
					LoginURL: "/accounts/login",
				})
			})

			// Seed workspaces (tenant 1 and tenant 2).
			ws1 := SaasWorkspace{Name: "Acme Corp", Slug: "acme", Version: 1}
			ws2 := SaasWorkspace{Name: "Globex Inc", Slug: "globex", Version: 1}
			if err := db.Create(&ws1).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Create(&ws2).Error; err != nil {
				t.Fatal(err)
			}

			anon := apptest.NewClient(h.App)
			viewer := loginClient(t, h.App, 99, ws1.ID, "viewer")
			editorA := loginClient(t, h.App, 1, ws1.ID, "editor")
			otherEditorA := loginClient(t, h.App, 3, ws1.ID, "editor")
			editorB := loginClient(t, h.App, 2, ws2.ID, "editor")

			// Full CRUD lifecycle for SaasProject via apptest.AssertCRUD.
			apptest.AssertCRUD(t, apptest.CRUDSpec{
				BasePath:            "/projects/",
				AnonClient:          anon,
				UnauthorizedClient:  viewer,
				Client:              editorA,
				CreateForm:          url.Values{"name": {"Core Platform"}, "code": {"CORE"}},
				UpdateForm:          url.Values{"name": {"Core Platform v2"}, "code": {"CORE2"}},
				InvalidForm:         url.Values{"name": {""}, "code": {"BAD"}},
				ExpectCreatedText:   "Core Platform",
				ExpectUpdatedText:   "Core Platform v2",
				CheckOptimisticLock: true,
				MaxQueries:          8,
				QueryStats:          stats,
			})

			// Seed persistent projects for Tenant 1 (5 projects) and Tenant 2 (1 project).
			var t1Projs []SaasProject
			for i := 1; i <= 5; i++ {
				p := SaasProject{TenantID: ws1.ID, OwnerID: 1, Name: fmt.Sprintf("Proj-%d", i), Code: fmt.Sprintf("P%d", i), Version: 1}
				if err := db.Create(&p).Error; err != nil {
					t.Fatal(err)
				}
				t1Projs = append(t1Projs, p)
			}
			t2Proj := SaasProject{TenantID: ws2.ID, OwnerID: 2, Name: "Tenant2SecretProj", Code: "SEC", Version: 1}
			if err := db.Create(&t2Proj).Error; err != nil {
				t.Fatal(err)
			}

			proj1ID := strconv.FormatInt(t1Projs[0].ID, 10)
			proj2ID := strconv.FormatInt(t1Projs[1].ID, 10)

			// Full CRUD lifecycle for SaasTask via apptest.AssertCRUD.
			apptest.AssertCRUD(t, apptest.CRUDSpec{
				BasePath:           "/tasks/",
				AnonClient:         anon,
				UnauthorizedClient: viewer,
				Client:             editorA,
				CreateForm: url.Values{
					"title":      {"Implement Tenant Isolation"},
					"project_id": {proj1ID},
					"status":     {"open"},
					"priority":   {"high"},
					"notes":      {"Verify FOR UPDATE and TenantScope."},
				},
				UpdateForm: url.Values{
					"title":      {"Implement Tenant Isolation v2"},
					"project_id": {proj2ID},
					"status":     {"in_progress"},
					"priority":   {"normal"},
					"notes":      {"Updated notes."},
				},
				InvalidForm: url.Values{
					"title":      {""},
					"project_id": {proj1ID},
					"status":     {"open"},
				},
				ExpectCreatedText:   "Implement Tenant Isolation",
				ExpectUpdatedText:   "Implement Tenant Isolation v2",
				CheckOptimisticLock: true,
				MaxQueries:          8,
				QueryStats:          stats,
			})

			// Create persistent Tenant 1 task owned by editorA.
			created := editorA.SubmitForm(t, "/tasks/new", "/tasks/new", url.Values{
				"title":      {"Tenant1 Owner1 Task"},
				"project_id": {proj1ID},
				"status":     {"open"},
				"priority":   {"high"},
				"notes":      {"Confidential tenant 1 work."},
			}).Status(t, http.StatusSeeOther)
			taskLoc := created.HTTP.Header.Get("Location")

			// Cross-tenant isolation: Tenant B (editorB) gets 404 on Tenant A's project & task routes.
			projLoc := fmt.Sprintf("/projects/%d", t1Projs[0].ID)
			editorB.Get(t, projLoc).Status(t, http.StatusNotFound)
			editorB.Get(t, projLoc+"/edit").Status(t, http.StatusNotFound)
			editorB.Get(t, taskLoc).Status(t, http.StatusNotFound)
			editorB.Get(t, taskLoc+"/edit").Status(t, http.StatusNotFound)
			editorB.Get(t, taskLoc+"/delete").Status(t, http.StatusNotFound)
			csrfB := editorB.CSRFToken(t, "/tasks/new")
			editorB.PostForm(t, taskLoc+"/complete", url.Values{"csrf_token": {csrfB}}).Status(t, http.StatusNotFound)
			editorB.PostForm(t, taskLoc+"/delete", url.Values{"csrf_token": {csrfB}, "_version": {"1"}}).Status(t, http.StatusNotFound)

			// Tenant B list never leaks Tenant A rows, and Tenant B cannot assign Tenant A's project_id (422).
			editorB.Get(t, "/tasks/").Status(t, http.StatusOK).NotContains(t, "Tenant1 Owner1 Task").NotContains(t, "Proj-1")
			editorB.SubmitForm(t, "/tasks/new", "/tasks/new", url.Values{
				"title":      {"CrossTenantFK"},
				"project_id": {proj1ID},
				"status":     {"open"},
				"priority":   {"normal"},
			}).Status(t, http.StatusUnprocessableEntity)

			// Same-tenant non-owner (otherEditorA) gets 403 via PolicyOwner.
			otherEditorA.Get(t, taskLoc).Status(t, http.StatusForbidden)
			otherEditorA.Get(t, taskLoc+"/edit").Status(t, http.StatusForbidden)
			csrfOther := otherEditorA.CSRFToken(t, "/tasks/new")
			otherEditorA.PostForm(t, taskLoc+"/complete", url.Values{"csrf_token": {csrfOther}}).Status(t, http.StatusForbidden)

			// Custom Complete member action: missing CSRF -> 403; valid POST -> 303 + flash + status done.
			editorA.PostForm(t, taskLoc+"/complete", nil).Status(t, http.StatusForbidden)
			csrfA := editorA.CSRFToken(t, taskLoc)
			editorA.PostForm(t, taskLoc+"/complete", url.Values{"csrf_token": {csrfA}}).Status(t, http.StatusSeeOther)
			detailAfterComplete := editorA.Get(t, taskLoc).Status(t, http.StatusOK).Contains(t, "Task completed.")
			if !strings.Contains(strings.ToLower(string(detailAfterComplete.Body)), "done") {
				t.Fatalf("expected status done in detail body")
			}
			var completedTask SaasTask
			if err := db.Where("title = ?", "Tenant1 Owner1 Task").First(&completedTask).Error; err != nil || completedTask.Status != "done" {
				t.Fatalf("expected DB task status done, got %+v err=%v", completedTask, err)
			}

			// Seed 15 tasks across 5 projects in Tenant 1 and 1 task in Tenant 2 for N+1 and htmx checks.
			for i := 1; i <= 15; i++ {
				pid := t1Projs[(i-1)%len(t1Projs)].ID
				if err := db.Create(&SaasTask{
					TenantID:  ws1.ID,
					OwnerID:   1,
					ProjectID: pid,
					Title:     fmt.Sprintf("SprintTask-%02d", i),
					Status:    "open",
					Priority:  "normal",
					Version:   1,
				}).Error; err != nil {
					t.Fatal(err)
				}
			}
			if err := db.Create(&SaasTask{
				TenantID:  ws2.ID,
				OwnerID:   2,
				ProjectID: t2Proj.ID,
				Title:     "Tenant2SecretTask",
				Status:    "open",
				Priority:  "normal",
				Version:   1,
			}).Error; err != nil {
				t.Fatal(err)
			}

			// Zero N+1 check on 10 rows across 5 projects: <= 5 queries.
			stats.Reset()
			listResp := editorA.Get(t, "/tasks/").Status(t, http.StatusOK)
			listResp.Contains(t, "Proj-1").Contains(t, "Proj-5").NotContains(t, "Tenant2SecretTask").NotContains(t, "Tenant2SecretProj")
			if got := stats.Snapshot().Count; got > 5 {
				t.Fatalf("%s N+1 violation: GET /tasks/ executed %d queries (want <= 5)", v.name, got)
			}

			// htmx partial swap on list.
			partial := editorA.Request(t, http.MethodGet, "/tasks/?q=SprintTask-03", nil, http.Header{
				"HX-Request":      {"true"},
				"HX-Request-Type": {"partial"},
			}).Status(t, http.StatusOK)
			partial.Contains(t, `id="saas_tasks-results"`).Contains(t, "SprintTask-03").NotContains(t, "<!doctype html>")
			if vary := strings.ToLower(strings.Join(partial.HTTP.Header.Values("Vary"), ",")); !strings.Contains(vary, "hx-request") {
				t.Fatalf("missing Vary: HX-Request header: %q", vary)
			}

			if v.checkHXPost {
				tok := editorA.CSRFToken(t, "/tasks/new")
				hxCreate := editorA.Request(t, http.MethodPost, "/tasks/new", strings.NewReader(url.Values{
					"csrf_token": {tok},
					"title":      {"HTMX Task"},
					"project_id": {proj1ID},
					"status":     {"open"},
					"priority":   {"normal"},
				}.Encode()), http.Header{
					"Content-Type": {"application/x-www-form-urlencoded"},
					"HX-Request":   {"true"},
				}).Status(t, http.StatusOK)
				if redir := hxCreate.HTTP.Header.Get("HX-Redirect"); !strings.HasPrefix(redir, "/tasks/") {
					t.Fatalf("expected HX-Redirect to /tasks/..., got %q", redir)
				}
			}

			// Site smoke check across /tasks/ and /projects/.
			smoke := apptest.DefaultSmokeOptions()
			smoke.IgnorePrefixes = []string{"/accounts/"}
			apptest.AssertSiteSmokeWithOptions(t, editorA, smoke, "/tasks/", "/projects/")
		})
	}
}

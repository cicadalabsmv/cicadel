package codegenbench

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

func TestB1BlogManualVsResource(t *testing.T) {
	t.Parallel()
	variants := []struct {
		name  string
		build func(B1Config) ([]urls.Route, error)
	}{
		{name: "Manual_v0.6.0", build: NewB1Manual},
		{name: "Declarative_Resource", build: NewB1Resource},
	}

	for _, v := range variants {
		t.Run(v.name, func(t *testing.T) {
			t.Parallel()
			db, stats := setupB1DB(t)
			h := buildBenchApp(t, db, stats, func(s *security.Sessions) ([]urls.Route, error) {
				return v.build(B1Config{
					DB:        db,
					CSRFToken: s.CSRFToken,
					UserID: func(r *http.Request) int64 {
						id, _ := s.Get(r.Context(), "uid").(int64)
						return id
					},
					LoginURL: "/accounts/login",
				})
			})

			anon := apptest.NewClient(h.App)
			authorA := loginClient(t, h.App, 1, 0, "author")
			authorB := loginClient(t, h.App, 2, 0, "author")

			// Seed 5 categories and 15 posts for search, filter, sort, pagination, and N+1 checks.
			var cats []BlogCategory
			for i := 1; i <= 5; i++ {
				c := BlogCategory{Name: fmt.Sprintf("Cat-%d", i), Slug: fmt.Sprintf("cat-%d", i), Version: 1}
				if err := db.Create(&c).Error; err != nil {
					t.Fatal(err)
				}
				cats = append(cats, c)
			}

			// Category CRUD via apptest.AssertCRUD (public read verified separately below).
			apptest.AssertCRUD(t, apptest.CRUDSpec{
				BasePath:            "/categories/",
				Client:              authorA,
				CreateForm:          url.Values{"name": {"Release Notes"}, "slug": {"release-notes"}},
				UpdateForm:          url.Values{"name": {"Release Notes v2"}, "slug": {"release-notes-v2"}},
				InvalidForm:         url.Values{"name": {""}, "slug": {"release-notes"}},
				ExpectCreatedText:   "Release Notes",
				ExpectUpdatedText:   "Release Notes v2",
				CheckOptimisticLock: true,
				MaxQueries:          8,
				QueryStats:          stats,
			})

			// Post CRUD via apptest.AssertCRUD.
			cat1ID := strconv.FormatInt(cats[0].ID, 10)
			cat2ID := strconv.FormatInt(cats[1].ID, 10)
			apptest.AssertCRUD(t, apptest.CRUDSpec{
				BasePath: "/posts/",
				Client:   authorA,
				CreateForm: url.Values{
					"title":       {"Launching Cicadel Codegen"},
					"slug":        {"launching-cicadel-codegen"},
					"category_id": {cat1ID},
					"body":        {"Declarative resources with views.Resource and ui/kit."},
					"published":   {"on"},
				},
				UpdateForm: url.Values{
					"title":       {"Launching Cicadel Codegen v2"},
					"slug":        {"launching-cicadel-codegen-v2"},
					"category_id": {cat2ID},
					"body":        {"Updated editorial body."},
					"published":   {"on"},
				},
				InvalidForm: url.Values{
					"title": {""},
					"slug":  {"bad"},
					"body":  {"Missing title"},
				},
				ExpectCreatedText:   "Launching Cicadel Codegen",
				ExpectUpdatedText:   "Launching Cicadel Codegen v2",
				CheckOptimisticLock: true,
				MaxQueries:          8,
				QueryStats:          stats,
			})

			// Create a persistent post authored by authorA for public-read & cross-author tests.
			created := authorA.SubmitForm(t, "/posts/new", "/posts/new", url.Values{
				"title":       {"Author A Essay"},
				"slug":        {"author-a-essay"},
				"category_id": {cat1ID},
				"body":        {"Original essay content."},
				"published":   {"on"},
			}).Status(t, http.StatusSeeOther)
			postLoc := created.HTTP.Header.Get("Location")

			// Verify flash message on redirect target.
			authorA.Get(t, postLoc).Status(t, http.StatusOK).Contains(t, "Post created.")

			// PolicyPublicReadAuthWrite: anon can read list and detail, cannot write.
			anon.Get(t, "/posts/").Status(t, http.StatusOK).Contains(t, "Author A Essay")
			anon.Get(t, postLoc).Status(t, http.StatusOK).Contains(t, "Original essay content.")
			assertRedirectOrDenied(t, anon.Get(t, "/posts/new"))
			assertRedirectOrDenied(t, anon.PostForm(t, "/posts/new", url.Values{"title": {"x"}}))
			assertRedirectOrDenied(t, anon.Get(t, postLoc+"/edit"))
			assertRedirectOrDenied(t, anon.Get(t, postLoc+"/delete"))

			// Other author (authorB) can read, but receives 403 on authorA's edit/delete.
			authorB.Get(t, postLoc).Status(t, http.StatusOK)
			authorB.Get(t, postLoc+"/edit").Status(t, http.StatusForbidden)
			csrfB := authorB.CSRFToken(t, "/posts/new")
			authorB.PostForm(t, postLoc+"/edit", url.Values{"csrf_token": {csrfB}, "title": {"Hijacked"}, "slug": {"hijacked"}, "body": {"nope"}, "_version": {"1"}}).Status(t, http.StatusForbidden)
			authorB.Get(t, postLoc+"/delete").Status(t, http.StatusForbidden)
			authorB.PostForm(t, postLoc+"/delete", url.Values{"csrf_token": {csrfB}, "_version": {"1"}}).Status(t, http.StatusForbidden)

			// Seed 15 more posts across all 5 categories for pagination, search, filter, sort, and N+1 check.
			for i := 1; i <= 15; i++ {
				cid := cats[(i-1)%len(cats)].ID
				p := BlogPost{
					CategoryID: &cid,
					AuthorID:   1,
					Title:      fmt.Sprintf("Digest-%02d", i),
					Slug:       fmt.Sprintf("digest-%02d", i),
					Body:       "Weekly engineering notes.",
					Published:  i%2 == 0,
					Version:    1,
				}
				if err := db.Create(&p).Error; err != nil {
					t.Fatal(err)
				}
			}

			// Zero N+1 check: 10 rows per page across 5 categories must run <= 5 GORM queries.
			stats.Reset()
			listResp := anon.Get(t, "/posts/").Status(t, http.StatusOK)
			listResp.Contains(t, "Cat-1").Contains(t, "Cat-5")
			if got := stats.Snapshot().Count; got > 5 {
				t.Fatalf("%s N+1 violation: GET /posts/ executed %d queries (want <= 5)", v.name, got)
			}

			// Search, filter, sort, and pagination.
			anon.Get(t, "/posts/?q=Digest-07").Status(t, http.StatusOK).Contains(t, "Digest-07").NotContains(t, "Digest-02")
			anon.Get(t, "/posts/?category_id="+cat2ID).Status(t, http.StatusOK).Contains(t, "Cat-2")
			anon.Get(t, "/posts/?published=true").Status(t, http.StatusOK).Contains(t, "Digest-02")
			anon.Get(t, "/posts/?o=title").Status(t, http.StatusOK).Contains(t, "Author A Essay")
			anon.Get(t, "/posts/?page=2").Status(t, http.StatusOK)

			// Site smoke check (zero broken links, <title> present, CSRF on every POST form).
			smoke := apptest.DefaultSmokeOptions()
			smoke.IgnorePrefixes = []string{"/accounts/"}
			apptest.AssertSiteSmokeWithOptions(t, anon, smoke, "/posts/", "/categories/")
			apptest.AssertSiteSmokeWithOptions(t, authorA, smoke, "/posts/", "/categories/")
		})
	}
}

func assertRedirectOrDenied(t testing.TB, res *apptest.Response) {
	t.Helper()
	code := res.HTTP.StatusCode
	if code == http.StatusUnauthorized || code == http.StatusForbidden || code == http.StatusSeeOther || code == http.StatusFound {
		return
	}
	t.Fatalf("expected 401/403/302/303, got %d", code)
}

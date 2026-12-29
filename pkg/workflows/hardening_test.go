package workflows

import (
	"bytes"
	"strings"
	"testing"
)

func TestCheckE2EMutationInteractionDetectionAndBackfill(t *testing.T) {
	root := t.TempDir()

	writeProjectFile(t, root, "apps/checkout/views.go", `package checkout

import (
	"net/http"

	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"github.com/cicadalabsmv/cicadel/pkg/views"
	"github.com/cicadalabsmv/cicadel/pkg/workflows"
)

type Order struct{ ID int64 }

// cicadel:workflow READ-01 role=customer cadence=daily title="View Catalog"
// As a customer, I want to browse catalog items so that I can pick products.
func handleCatalog(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
}

// cicadel:workflow CHECKOUT-01 role=customer cadence=on-demand title="Complete Checkout"
// As a customer, I want to enter shipping and confirm my order so that items ship.
func handleCheckoutStart(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
}

// cicadel:workflow-part CHECKOUT-01 step="shipping"
func handleCheckoutShipping(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, "/checkout/confirm", http.StatusSeeOther)
}

// cicadel:workflow-part CHECKOUT-01 step="confirm"
func handleCheckoutConfirm(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, "/checkout/done", http.StatusSeeOther)
}

// cicadel:workflow DELETE-01 role=admin cadence=on-demand title="Remove Order"
// As an admin, I want to remove cancelled orders so that records stay clean.
func handleDeleteOrder(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
}

func Routes() []urls.Route {
	_, _ = views.NewResource(views.ResourceConfig[Order]{
		Prefix:    "/admin/orders",
		Namespace: "orders",
		Scope:     func(*http.Request) any { return nil },
		Policy:    func(*http.Request) any { return nil },
		CSRFToken: func(*http.Request) string { return "tok" },
		Workflow: &workflows.Spec{
			ID:    "CRUD-01",
			Roles: []string{"admin"},
			Story: "As an admin, I want to manage orders so that fulfillment stays accurate.",
		},
		Actions: []views.Action[Order]{
			{
				Name: "approve",
				Workflow: &workflows.Spec{
					ID:    "ACTION-01",
					Roles: []string{"admin"},
					Story: "As an admin, I want to approve an order so that shipping starts.",
				},
			},
		},
	})
	return []urls.Route{
		urls.Path("GET", "/catalog", "checkout:catalog", handleCatalog),
		urls.Path("GET", "/checkout", "checkout:start", handleCheckoutStart),
		urls.Path("POST", "/checkout/shipping", "checkout:shipping", handleCheckoutShipping),
		urls.Path("POST", "/checkout/confirm", "checkout:confirm", handleCheckoutConfirm),
		urls.Path("DELETE", "/admin/orders/{id}", "orders:delete", handleDeleteOrder),
	}
}
`)

	// Browser E2E tests that ONLY visit GET pages (no browser mutation interaction calls).
	writeProjectFile(t, root, "apps/checkout/e2e_test.go", `package checkout

import "testing"

type fakePage struct{}
func (fakePage) Goto(string) {}
func (fakePage) NavClick(string) {}
func (fakePage) ExpectHeading(string) {}
func (fakePage) FillForm(map[string]string) {}
func (fakePage) SubmitForm(string) {}
func (fakePage) Click() {}
func (fakePage) ConfirmAction(string) {}

type fakeSuite struct{}
func (fakeSuite) Workflow(any) {}

type workflowMeta struct{ ID string }

// cicadel:e2e READ-01
func TestReadCatalogE2E(t *testing.T) {
	var p fakePage
	p.Goto("/catalog")
	p.NavClick("Catalog")
	p.ExpectHeading("Catalog")
}

// cicadel:e2e CHECKOUT-01
func TestCheckoutGetOnlyE2E(t *testing.T) {
	var p fakePage
	p.Goto("/checkout")
	p.ExpectHeading("Checkout")
}

func TestOrdersCRUDE2E(t *testing.T) {
	var s fakeSuite
	var p fakePage
	s.Workflow(workflowMeta{ID: "CRUD-01"})
	s.Workflow(workflowMeta{ID: "ACTION-01"})
	p.Goto("/admin/orders")
}
`)

	if _, err := Generate(GenerateOptions{Dir: root}); err != nil {
		t.Fatalf("Generate: %v", err)
	}

	// Non-strict mode: warnings only (OK=true), READ-01 has ZERO findings,
	// CHECKOUT-01 / CRUD-01 / ACTION-01 emit CodeE2EMissingMutation, DELETE-01 emits CodeUncoveredE2E.
	nonStrict, err := Check(CheckOptions{Dir: root, Strict: false, CheckDocs: true})
	if err != nil {
		t.Fatalf("Check non-strict: %v", err)
	}
	if !nonStrict.OK {
		t.Fatalf("expected non-strict check to pass with warnings, got findings: %+v", nonStrict.Findings)
	}

	mutByID := map[string]Finding{}
	for _, f := range nonStrict.Findings {
		if f.WorkflowID == "READ-01" {
			t.Errorf("read-only GET workflow READ-01 must have zero findings, got: %+v", f)
		}
		if f.Code == CodeE2EMissingMutation {
			if f.Severity != SeverityWarning {
				t.Errorf("non-strict %s severity = %q, want warning", f.Code, f.Severity)
			}
			mutByID[f.WorkflowID] = f
		}
		if f.Code == CodeUncoveredE2E && f.WorkflowID == "DELETE-01" {
			if !strings.Contains(f.FixHint, "DELETE /admin/orders/{id}") {
				t.Errorf("uncovered mutation workflow fix hint should name mutation route, got: %q", f.FixHint)
			}
		}
	}
	for _, wantID := range []string{"CHECKOUT-01", "CRUD-01", "ACTION-01"} {
		f, ok := mutByID[wantID]
		if !ok {
			t.Errorf("expected %s for workflow %s; findings=%+v", CodeE2EMissingMutation, wantID, nonStrict.Findings)
			continue
		}
		if wantID == "CHECKOUT-01" {
			for _, ep := range []string{"POST /checkout/shipping [shipping]", "POST /checkout/confirm [confirm]"} {
				if !strings.Contains(f.Message, ep) || !strings.Contains(f.FixHint, ep) {
					t.Errorf("CHECKOUT-01 finding should surface %q in message and hint:\n  msg=%q\n  hint=%q", ep, f.Message, f.FixHint)
				}
			}
		}
	}

	// Strict mode escalates CodeE2EMissingMutation to error.
	strictRep, err := Check(CheckOptions{Dir: root, Strict: true, CheckDocs: true})
	if err != nil {
		t.Fatalf("Check strict: %v", err)
	}
	if strictRep.OK {
		t.Fatal("expected strict check to fail on missing browser mutation interactions")
	}
	var strictMutCount int
	for _, f := range strictRep.Findings {
		if f.Code == CodeE2EMissingMutation {
			if f.Severity != SeverityError {
				t.Errorf("strict %s severity = %q, want error", f.Code, f.Severity)
			}
			strictMutCount++
		}
	}
	if strictMutCount != 3 {
		t.Fatalf("strict CodeE2EMissingMutation count = %d, want 3 (findings=%+v)", strictMutCount, strictRep.Findings)
	}

	// Backfill report surfaces both Uncovered.MutationEndpoints and MutationGaps.
	bf, err := BuildBackfillReport(BackfillOptions{Dir: root})
	if err != nil {
		t.Fatalf("BuildBackfillReport: %v", err)
	}
	if len(bf.Uncovered) != 1 || bf.Uncovered[0].ID != "DELETE-01" || len(bf.Uncovered[0].MutationEndpoints) != 1 {
		t.Fatalf("unexpected uncovered workflows: %+v", bf.Uncovered)
	}
	if len(bf.MutationGaps) != 3 {
		t.Fatalf("expected 3 mutation gaps in backfill report, got %+v", bf.MutationGaps)
	}
	var textBuf bytes.Buffer
	if err := FormatBackfillText(&textBuf, bf); err != nil {
		t.Fatal(err)
	}
	text := textBuf.String()
	for _, want := range []string{
		"mutations to exercise in Chrome: DELETE /admin/orders/{id}",
		"E2E mutation gaps",
		"CHECKOUT-01",
		"POST /checkout/shipping [shipping], POST /checkout/confirm [confirm]",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("FormatBackfillText missing %q:\n%s", want, text)
		}
	}

	// Now exercise mutations directly AND via a local helper in a sibling *_test.go file.
	writeProjectFile(t, root, "apps/checkout/helpers_test.go", `package checkout

func completeCheckoutInBrowser(p fakePage) {
	p.FillForm(map[string]string{"Address": "123 Main"})
	p.SubmitForm("Continue")
}
`)
	writeProjectFile(t, root, "apps/checkout/e2e_test.go", `package checkout

import "testing"

type fakePage struct{}
func (fakePage) Goto(string) {}
func (fakePage) NavClick(string) {}
func (fakePage) ExpectHeading(string) {}
func (fakePage) FillForm(map[string]string) {}
func (fakePage) SubmitForm(string) {}
func (fakePage) Click() {}
func (fakePage) ConfirmAction(string) {}

type fakeSuite struct{}
func (fakeSuite) Workflow(any) {}

type workflowMeta struct{ ID string }

// cicadel:e2e READ-01
func TestReadCatalogE2E(t *testing.T) {
	var p fakePage
	p.Goto("/catalog")
}

// cicadel:e2e CHECKOUT-01
func TestCheckoutFullE2E(t *testing.T) {
	var p fakePage
	p.Goto("/checkout")
	completeCheckoutInBrowser(p)
}

func TestOrdersCRUDE2E(t *testing.T) {
	var s fakeSuite
	var p fakePage
	s.Workflow(workflowMeta{ID: "CRUD-01"})
	s.Workflow(workflowMeta{ID: "ACTION-01"})
	p.Goto("/admin/orders")
	p.Click()
}

// cicadel:e2e DELETE-01
func TestDeleteOrderE2E(t *testing.T) {
	var p fakePage
	p.ConfirmAction("Delete")
}
`)
	if _, err := Generate(GenerateOptions{Dir: root}); err != nil {
		t.Fatalf("Generate after fixing E2E tests: %v", err)
	}
	cleanRep, err := Check(CheckOptions{Dir: root, Strict: true, CheckDocs: true})
	if err != nil {
		t.Fatalf("Check clean strict: %v", err)
	}
	if !cleanRep.OK || len(cleanRep.Findings) != 0 {
		t.Fatalf("expected clean strict check after adding browser mutation interactions, got findings: %+v", cleanRep.Findings)
	}
}

func TestCheckCrossOriginFormRedirectLinter(t *testing.T) {
	root := t.TempDir()

	writeProjectFile(t, root, "apps/oauth/views.go", `package oauth

import (
	"fmt"
	"net/http"

	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

type CheckoutSession struct{ URL string }

// cicadel:workflow OAUTH-01 role=member title="Approve OAuth Consent"
// As a member, I want to approve OAuth access so that the client app can sign in.
func handleConsentUnsafe(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	callbackURL := r.FormValue("redirect_uri")
	http.Redirect(w, r, callbackURL, http.StatusFound)
}

// cicadel:workflow PAY-01 role=member title="Start Stripe Checkout"
// As a member, I want to start checkout so that I can pay for my subscription.
func handleStripeUnsafe(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, "https://checkout.stripe.com/c/pay/cs_test", http.StatusSeeOther)
}

// cicadel:workflow OAUTH-02 role=member title="Approve Safe OAuth Consent"
// As a member, I want to approve OAuth access safely so that CSP permits the callback redirect.
func handleConsentSafeHelper(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	callbackURL := r.FormValue("redirect_uri")
	_ = security.AllowFormRedirect(w, callbackURL)
	http.Redirect(w, r, callbackURL, http.StatusFound)
}

// cicadel:workflow PAY-02 role=member title="Start Wrapped Stripe Checkout"
// As a member, I want to start checkout with middleware CSP so that browsers follow the redirect.
func handleStripeWrapped(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	sess := CheckoutSession{URL: "https://checkout.stripe.com/c/pay/cs_test"}
	http.Redirect(w, r, sess.URL, http.StatusSeeOther)
}

// cicadel:workflow LOCAL-01 role=member title="Update Profile"
// As a member, I want to update my profile so that my details stay accurate.
func handleLocalRedirects(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id := "42"
	next := "/profile/" + id
	if r.FormValue("mode") == "fmt" {
		http.Redirect(w, r, fmt.Sprintf("/profile/%s", id), http.StatusSeeOther)
		return
	}
	if r.FormValue("mode") == "var" {
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/profile", http.StatusSeeOther)
}

// cicadel:workflow SSO-01 role=public title="Start External SSO"
// As a visitor, I want to begin SSO login so that I can authenticate with my identity provider.
func handleGETExternalRedirect(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "https://idp.example.com/authorize", http.StatusFound)
}

func Routes() []urls.Route {
	return []urls.Route{
		urls.Path("POST", "/oauth/authorize", "oauth:authorize", handleConsentUnsafe),
		urls.Path("POST", "/billing/checkout", "billing:checkout", handleStripeUnsafe),
		urls.Path("POST", "/oauth/safe", "oauth:safe", handleConsentSafeHelper),
		urls.Path("POST", "/billing/wrapped", "billing:wrapped", security.WithFormActionFunc(handleStripeWrapped, "https://checkout.stripe.com")),
		urls.Path("POST", "/profile", "profile:update", handleLocalRedirects),
		urls.LoginNotRequired(urls.Path("GET", "/sso/start", "sso:start", handleGETExternalRedirect)),
	}
}
`)

	writeProjectFile(t, root, "apps/oauth/e2e_test.go", `package oauth

import "testing"

type p struct{}
func (p) SubmitForm(string) {}

// cicadel:e2e OAUTH-01, PAY-01, OAUTH-02, PAY-02, LOCAL-01, SSO-01
func TestOAuthFlowsE2E(t *testing.T) {
	var page p
	page.SubmitForm("Approve")
}
`)

	if _, err := Generate(GenerateOptions{Dir: root}); err != nil {
		t.Fatalf("Generate: %v", err)
	}

	nonStrict, err := Check(CheckOptions{Dir: root, Strict: false, CheckDocs: true})
	if err != nil {
		t.Fatalf("Check non-strict: %v", err)
	}
	if !nonStrict.OK {
		t.Fatalf("expected non-strict check to pass (warnings only), got: %+v", nonStrict.Findings)
	}

	gotIDs := map[string]Finding{}
	for _, f := range nonStrict.Findings {
		if f.Code != CodeCrossOriginFormRedirect {
			t.Errorf("unexpected finding code %s: %+v", f.Code, f)
			continue
		}
		if f.Severity != SeverityWarning {
			t.Errorf("expected warning in non-strict mode, got %+v", f)
		}
		gotIDs[f.WorkflowID] = f
	}
	if len(gotIDs) != 2 {
		t.Fatalf("expected exactly 2 %s findings (OAUTH-01, PAY-01), got %+v", CodeCrossOriginFormRedirect, nonStrict.Findings)
	}
	for _, wantID := range []string{"OAUTH-01", "PAY-01"} {
		f, ok := gotIDs[wantID]
		if !ok {
			t.Errorf("missing %s for %s", CodeCrossOriginFormRedirect, wantID)
			continue
		}
		if !strings.Contains(f.FixHint, "security.AllowFormRedirect") || !strings.Contains(f.FixHint, "form-action") {
			t.Errorf("FixHint should explain form-action trap and point to security.AllowFormRedirect: %q", f.FixHint)
		}
	}
	for _, cleanID := range []string{"OAUTH-02", "PAY-02", "LOCAL-01", "SSO-01"} {
		if _, bad := gotIDs[cleanID]; bad {
			t.Errorf("workflow %s must NOT trigger %s", cleanID, CodeCrossOriginFormRedirect)
		}
	}

	// Strict mode must escalate CodeCrossOriginFormRedirect to error.
	strictRep, err := Check(CheckOptions{Dir: root, Strict: true, CheckDocs: true})
	if err != nil {
		t.Fatalf("Check strict: %v", err)
	}
	if strictRep.OK || strictRep.Summary.Errors != 2 {
		t.Fatalf("expected strict check to fail with 2 errors, got ok=%v summary=%+v findings=%+v", strictRep.OK, strictRep.Summary, strictRep.Findings)
	}
}

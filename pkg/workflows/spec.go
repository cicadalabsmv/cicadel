package workflows

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// E2E coverage classifications assigned to each workflow in a scanned catalog.
const (
	CoverageNone    = "None"
	CoveragePartial = "Partial"
	CoverageFull    = "Full"
)

// E2E link source kinds recorded during test scanning.
const (
	E2EKindBrowser = "e2e"
	E2EKindComment = "comment"
	E2EKindLink    = "link"
)

var (
	workflowIDPattern   = regexp.MustCompile(`^[A-Z][A-Z0-9_]*-[0-9]{2,}$`)
	roleSlugPattern     = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)
	userStoryPattern    = regexp.MustCompile(`^(?i:as an?) ([a-zA-Z][a-zA-Z0-9 _-]*),\s*(?i:i want to) (.+?)\s+(?i:so that) (.+)$`)
	earsModalPattern    = regexp.MustCompile(`(?i)\bshall(?:\s+not)?\b`)
	earsCommaThenTheRe  = regexp.MustCompile(`^(.+?),\s*(?:(?i:then)\s+)?(?i:the)\s+([^,;]+)$`)
	earsSpaceThenTheRe  = regexp.MustCompile(`^(.+?)\s+(?i:then)\s+(?i:the)\s+([^,;]+)$`)
	earsSpaceUpperTheRe = regexp.MustCompile(`^(.+?)\s+THE\s+([^,;]+)$`)
	earsIfThenTheRe     = regexp.MustCompile(`^(.+?)(?:,\s*|\s+)(?i:then)\s+(?i:the)\s+([^,;]+)$`)
)

// Spec describes a user-facing workflow requirement attached to a route,
// resource, action, or HTTP handler.
type Spec struct {
	ID                 string     `json:"id,omitempty"`
	PartOf             string     `json:"part_of,omitempty"`
	Step               string     `json:"step,omitempty"`
	Roles              []string   `json:"roles,omitempty"`
	Title              string     `json:"title,omitempty"`
	Description        string     `json:"description,omitempty"`
	Story              string     `json:"story,omitempty"`
	AcceptanceCriteria []string   `json:"acceptance_criteria,omitempty"`
	Cadence            string     `json:"cadence,omitempty"`
	Module             string     `json:"module,omitempty"`
	Method             string     `json:"method,omitempty"`
	Path               string     `json:"path,omitempty"`
	RouteName          string     `json:"route_name,omitempty"`
	Symbol             string     `json:"symbol,omitempty"`
	AuthSummary        string     `json:"auth_summary,omitempty"`
	NegativeBoundaries []string   `json:"negative_boundaries,omitempty"`
	Handoffs           []Handoff  `json:"handoffs,omitempty"`
	Endpoints          []Endpoint `json:"endpoints,omitempty"`
	Internal           bool       `json:"internal,omitempty"`
	InternalReason     string     `json:"internal_reason,omitempty"`
	File               string     `json:"file,omitempty"`
	Line               int        `json:"line,omitempty"`
	E2ECoverage        string     `json:"e2e_coverage,omitempty"`
	E2ETests           []E2ELink  `json:"e2e_tests,omitempty"`
}

// Endpoint records a connected route or handler participating in a multi-view
// workflow (declared via cicadel:workflow-part or urls.WithWorkflowPart).
type Endpoint struct {
	Method      string `json:"method,omitempty"`
	Path        string `json:"path,omitempty"`
	RouteName   string `json:"route_name,omitempty"`
	Symbol      string `json:"symbol,omitempty"`
	File        string `json:"file,omitempty"`
	Line        int    `json:"line,omitempty"`
	HandlerFile string `json:"handler_file,omitempty"`
	HandlerLine int    `json:"handler_line,omitempty"`
	Step        string `json:"step,omitempty"`
}

// PartSpec builds a workflow part specification that links a route or handler
// to an existing workflow identified by workflowID, with an optional step label.
func PartSpec(workflowID string, step ...string) Spec {
	s := Spec{
		PartOf: strings.TrimSpace(workflowID),
	}
	var parts []string
	for _, p := range step {
		if p = strings.TrimSpace(p); p != "" {
			parts = append(parts, p)
		}
	}
	if len(parts) > 0 {
		s.Step = strings.Join(parts, " ")
	}
	return s
}

// Clone returns a deep copy of s so callers cannot share mutable slices.
func (s Spec) Clone() Spec {
	out := s
	out.Roles = slices.Clone(s.Roles)
	out.AcceptanceCriteria = slices.Clone(s.AcceptanceCriteria)
	out.NegativeBoundaries = slices.Clone(s.NegativeBoundaries)
	out.Handoffs = slices.Clone(s.Handoffs)
	out.Endpoints = slices.Clone(s.Endpoints)
	out.E2ETests = slices.Clone(s.E2ETests)
	return out
}

// CloneSpec returns a deep copy of spec, or nil if spec is nil.
func CloneSpec(spec *Spec) *Spec {
	if spec == nil {
		return nil
	}
	cp := spec.Clone()
	return &cp
}

// Handoff describes a cross-role lifecycle transition from one workflow to
// another.
type Handoff struct {
	FromRole     string `json:"from_role,omitempty"`
	ToRole       string `json:"to_role,omitempty"`
	ToWorkflowID string `json:"to_workflow_id"`
	Description  string `json:"description,omitempty"`
}

// E2ELink records a test file reference that exercises a workflow.
type E2ELink struct {
	WorkflowID string `json:"workflow_id"`
	TestName   string `json:"test_name,omitempty"`
	File       string `json:"file"`
	Line       int    `json:"line"`
	Kind       string `json:"kind"`
}

// ValidationError describes a contract violation on a Spec.
type ValidationError struct {
	Code    string `json:"code"`
	Field   string `json:"field"`
	Message string `json:"message"`
}

// Error implements the error interface.
func (e ValidationError) Error() string {
	if e.Field != "" {
		return fmt.Sprintf("%s (%s): %s", e.Code, e.Field, e.Message)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

// Link returns workflowID unchanged so non-browser tests can declare statically
// scannable traceability links without importing browser E2E helpers.
func Link(workflowID string) string {
	return workflowID
}

// ValidWorkflowID reports whether id matches the canonical workflow ID pattern
// ^[A-Z][A-Z0-9_]*-[0-9]{2,}$ (for example "ADMIN-01" or "MEMBER-03").
func ValidWorkflowID(id string) bool {
	return workflowIDPattern.MatchString(id)
}

// ValidUserStory reports whether story matches the enforced user-story format:
// "As a(n) <role>, I want to <action> so that <outcome>" with non-empty action
// and outcome clauses.
func ValidUserStory(story string) bool {
	trimmed := strings.TrimSpace(story)
	if trimmed == "" {
		return false
	}
	m := userStoryPattern.FindStringSubmatch(trimmed)
	if len(m) != 4 {
		return false
	}
	persona := strings.TrimSpace(m[1])
	action := strings.TrimSpace(m[2])
	outcome := strings.TrimSpace(strings.TrimRight(strings.TrimSpace(m[3]), ".!?"))
	return persona != "" && action != "" && outcome != ""
}

// ValidCadence reports whether cadence is empty (optional) or one of the
// recognized cadences: daily, weekly, monthly, setup, self-service, on-demand.
func ValidCadence(cadence string) bool {
	switch cadence {
	case "", "daily", "weekly", "monthly", "setup", "self-service", "on-demand":
		return true
	default:
		return false
	}
}

// ValidEARSStatement reports whether s conforms to strict EARS (Easy Approach
// to Requirements Syntax) with non-empty clauses and a required SHALL / SHALL NOT
// modal verb:
//   - Event-driven:  WHEN <trigger>, [THEN] THE <system> SHALL [NOT] <response>
//   - State-driven:  WHILE <state>, THE <system> SHALL [NOT] <response>
//   - Unwanted/Cond: IF <condition>, THEN THE <system> SHALL [NOT] <response>
//   - Optional:      WHERE <feature>, THE <system> SHALL [NOT] <response>
//   - Ubiquitous:    THE <system> SHALL [NOT] <response>
func ValidEARSStatement(s string) bool {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" || strings.ContainsAny(trimmed, "\n\r") {
		return false
	}
	loc := earsModalPattern.FindStringIndex(trimmed)
	if loc == nil {
		return false
	}
	left := strings.TrimSpace(trimmed[:loc[0]])
	right := strings.TrimSpace(trimmed[loc[1]:])
	if !hasMeaningfulText(right) {
		return false
	}

	lowerLeft := strings.ToLower(left)
	switch {
	case hasKeywordPrefix(lowerLeft, "when"):
		rest := strings.TrimSpace(left[len("when"):])
		return matchEARSConditionalLeft(rest, false)
	case hasKeywordPrefix(lowerLeft, "while"):
		rest := strings.TrimSpace(left[len("while"):])
		return matchEARSConditionalLeft(rest, false)
	case hasKeywordPrefix(lowerLeft, "where"):
		rest := strings.TrimSpace(left[len("where"):])
		return matchEARSConditionalLeft(rest, false)
	case hasKeywordPrefix(lowerLeft, "if"):
		rest := strings.TrimSpace(left[len("if"):])
		return matchEARSConditionalLeft(rest, true)
	case hasKeywordPrefix(lowerLeft, "the"):
		system := strings.TrimSpace(left[len("the"):])
		if strings.ContainsAny(system, ",;") {
			return false
		}
		return hasMeaningfulText(system)
	default:
		return false
	}
}

func hasKeywordPrefix(lower, kw string) bool {
	if !strings.HasPrefix(lower, kw) || len(lower) <= len(kw) {
		return false
	}
	next := lower[len(kw)]
	return next == ' ' || next == '\t'
}

func matchEARSConditionalLeft(rest string, requireThen bool) bool {
	if rest == "" {
		return false
	}
	if requireThen {
		m := earsIfThenTheRe.FindStringSubmatch(rest)
		if len(m) != 3 {
			return false
		}
		return hasMeaningfulText(m[1]) && hasMeaningfulText(m[2])
	}
	for _, re := range []*regexp.Regexp{earsCommaThenTheRe, earsSpaceThenTheRe, earsSpaceUpperTheRe} {
		if m := re.FindStringSubmatch(rest); len(m) == 3 {
			return hasMeaningfulText(m[1]) && hasMeaningfulText(m[2])
		}
	}
	return false
}

func hasMeaningfulText(s string) bool {
	trimmed := strings.TrimSpace(strings.Trim(strings.TrimSpace(s), ",.;:!?"))
	if trimmed == "" {
		return false
	}
	for _, r := range trimmed {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return true
		}
	}
	return false
}

// NormalizeRole trims surrounding whitespace, lowercases the role, and replaces
// internal spaces with hyphens.
func NormalizeRole(role string) string {
	r := strings.ToLower(strings.TrimSpace(role))
	if r == "" {
		return ""
	}
	parts := strings.Fields(r)
	return strings.Join(parts, "-")
}

// ValidRole reports whether role is a valid lowercase role slug.
func ValidRole(role string) bool {
	return roleSlugPattern.MatchString(role)
}

// ValidateSpec checks a Spec against the Cicadel workflow contract and returns
// all contract violations.
func ValidateSpec(spec Spec) []ValidationError {
	var errs []ValidationError

	if spec.Internal {
		if spec.ID != "" && !ValidWorkflowID(spec.ID) {
			errs = append(errs, ValidationError{
				Code:    CodeInvalidID,
				Field:   "id",
				Message: fmt.Sprintf("workflow ID %q must match ^[A-Z][A-Z0-9_]*-[0-9]{2,}$", spec.ID),
			})
		}
		if spec.PartOf != "" && !ValidWorkflowID(spec.PartOf) {
			errs = append(errs, ValidationError{
				Code:    CodeInvalidID,
				Field:   "part_of",
				Message: fmt.Sprintf("workflow part target ID %q must match ^[A-Z][A-Z0-9_]*-[0-9]{2,}$", spec.PartOf),
			})
		}
		for _, role := range spec.Roles {
			if !ValidRole(role) {
				errs = append(errs, ValidationError{
					Code:    CodeInvalidRole,
					Field:   "roles",
					Message: fmt.Sprintf("role %q must be a lowercase slug matching ^[a-z][a-z0-9_-]*$", role),
				})
			}
		}
		if spec.Story != "" && !ValidUserStory(spec.Story) {
			errs = append(errs, ValidationError{
				Code:    CodeInvalidStory,
				Field:   "story",
				Message: `user story must follow "As a(n) <role>, I want to <action> so that <outcome>"`,
			})
		}
		if spec.Cadence != "" && !ValidCadence(spec.Cadence) {
			errs = append(errs, ValidationError{
				Code:    CodeInvalidCadence,
				Field:   "cadence",
				Message: fmt.Sprintf("cadence %q must be one of daily, weekly, monthly, setup, self-service, on-demand", spec.Cadence),
			})
		}
		for i, ac := range spec.AcceptanceCriteria {
			if !ValidEARSStatement(ac) {
				errs = append(errs, ValidationError{
					Code:    CodeInvalidEARS,
					Field:   fmt.Sprintf("acceptance_criteria[%d]", i),
					Message: fmt.Sprintf("acceptance criterion %q must follow EARS syntax (WHEN/WHILE/IF...THEN/WHERE/THE <system> SHALL [NOT] <response>)", ac),
				})
			}
		}
		return errs
	}

	if spec.PartOf != "" {
		if !ValidWorkflowID(spec.PartOf) {
			errs = append(errs, ValidationError{
				Code:    CodeInvalidID,
				Field:   "part_of",
				Message: fmt.Sprintf("workflow part target ID %q must match ^[A-Z][A-Z0-9_]*-[0-9]{2,}$", spec.PartOf),
			})
		}
		if spec.ID != "" && !ValidWorkflowID(spec.ID) {
			errs = append(errs, ValidationError{
				Code:    CodeInvalidID,
				Field:   "id",
				Message: fmt.Sprintf("workflow ID %q must match ^[A-Z][A-Z0-9_]*-[0-9]{2,}$", spec.ID),
			})
		}
		return errs
	}

	if !ValidWorkflowID(spec.ID) {
		errs = append(errs, ValidationError{
			Code:    CodeInvalidID,
			Field:   "id",
			Message: fmt.Sprintf("workflow ID %q must match ^[A-Z][A-Z0-9_]*-[0-9]{2,}$", spec.ID),
		})
	}

	if len(spec.Roles) == 0 {
		errs = append(errs, ValidationError{
			Code:    CodeInvalidRole,
			Field:   "roles",
			Message: "at least one lowercase role slug is required",
		})
	} else {
		for _, role := range spec.Roles {
			if !ValidRole(role) {
				errs = append(errs, ValidationError{
					Code:    CodeInvalidRole,
					Field:   "roles",
					Message: fmt.Sprintf("role %q must be a lowercase slug matching ^[a-z][a-z0-9_-]*$", role),
				})
			}
		}
	}

	if !ValidUserStory(spec.Story) {
		errs = append(errs, ValidationError{
			Code:    CodeInvalidStory,
			Field:   "story",
			Message: `user story must follow "As a(n) <role>, I want to <action> so that <outcome>"`,
		})
	}

	if spec.Cadence != "" && !ValidCadence(spec.Cadence) {
		errs = append(errs, ValidationError{
			Code:    CodeInvalidCadence,
			Field:   "cadence",
			Message: fmt.Sprintf("cadence %q must be one of daily, weekly, monthly, setup, self-service, on-demand", spec.Cadence),
		})
	}

	for _, h := range spec.Handoffs {
		if h.ToWorkflowID != "" && !ValidWorkflowID(h.ToWorkflowID) {
			errs = append(errs, ValidationError{
				Code:    CodeInvalidID,
				Field:   "handoffs",
				Message: fmt.Sprintf("handoff target workflow ID %q must match ^[A-Z][A-Z0-9_]*-[0-9]{2,}$", h.ToWorkflowID),
			})
		}
	}

	for i, ac := range spec.AcceptanceCriteria {
		if !ValidEARSStatement(ac) {
			errs = append(errs, ValidationError{
				Code:    CodeInvalidEARS,
				Field:   fmt.Sprintf("acceptance_criteria[%d]", i),
				Message: fmt.Sprintf("acceptance criterion %q must follow EARS syntax (WHEN/WHILE/IF...THEN/WHERE/THE <system> SHALL [NOT] <response>)", ac),
			})
		}
	}

	return errs
}

// DeriveTitle builds a human-readable title from a Go symbol, route name, or
// URL path when Spec.Title is omitted.
func DeriveTitle(symbol, routeName, path string) string {
	if s := humanizeSymbol(symbol); s != "" {
		return s
	}
	if s := humanizeSlug(routeName); s != "" {
		return s
	}
	if s := humanizeSlug(path); s != "" {
		return s
	}
	return "Untitled Workflow"
}

func humanizeSymbol(sym string) string {
	sym = strings.TrimSpace(sym)
	if sym == "" {
		return ""
	}
	if idx := strings.LastIndex(sym, "."); idx >= 0 {
		sym = sym[idx+1:]
	}
	for _, prefix := range []string{"Handle", "handle", "New", "new"} {
		if len(sym) > len(prefix) && strings.HasPrefix(sym, prefix) {
			next := rune(sym[len(prefix)])
			if unicode.IsUpper(next) || next == '_' {
				sym = strings.TrimPrefix(sym, prefix)
				sym = strings.TrimLeft(sym, "_")
				break
			}
		}
	}
	for _, suffix := range []string{"HandlerFunc", "Handler", "Resource", "View"} {
		if len(sym) > len(suffix) && strings.HasSuffix(sym, suffix) {
			sym = strings.TrimSuffix(sym, suffix)
			sym = strings.TrimRight(sym, "_")
			break
		}
	}
	words := splitWords(sym)
	if len(words) == 0 {
		return ""
	}
	return titleCaseWords(words)
}

func humanizeSlug(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	raw = strings.NewReplacer(":", " ", "/", " ", "-", " ", "_", " ", "{", " ", "}", " ").Replace(raw)
	words := strings.Fields(raw)
	if len(words) == 0 {
		return ""
	}
	return titleCaseWords(words)
}

func splitWords(s string) []string {
	var words []string
	var cur []rune
	runes := []rune(s)
	for i, r := range runes {
		if r == '_' || r == '-' || unicode.IsSpace(r) {
			if len(cur) > 0 {
				words = append(words, string(cur))
				cur = cur[:0]
			}
			continue
		}
		if i > 0 && unicode.IsUpper(r) && len(cur) > 0 {
			prev := runes[i-1]
			nextLower := i+1 < len(runes) && unicode.IsLower(runes[i+1])
			if unicode.IsLower(prev) || unicode.IsDigit(prev) || (unicode.IsUpper(prev) && nextLower) {
				words = append(words, string(cur))
				cur = cur[:0]
			}
		}
		cur = append(cur, r)
	}
	if len(cur) > 0 {
		words = append(words, string(cur))
	}
	return words
}

func titleCaseWords(words []string) string {
	out := make([]string, 0, len(words))
	for _, w := range words {
		if w == "" {
			continue
		}
		runes := []rune(w)
		if isAllUpperASCII(w) && len(runes) <= 4 {
			out = append(out, w)
			continue
		}
		runes[0] = unicode.ToUpper(runes[0])
		for i := 1; i < len(runes); i++ {
			runes[i] = unicode.ToLower(runes[i])
		}
		out = append(out, string(runes))
	}
	return strings.Join(out, " ")
}

func isAllUpperASCII(s string) bool {
	hasLetter := false
	for _, r := range s {
		if r >= 'A' && r <= 'Z' {
			hasLetter = true
			continue
		}
		if r >= '0' && r <= '9' {
			continue
		}
		return false
	}
	return hasLetter
}

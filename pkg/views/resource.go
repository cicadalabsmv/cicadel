package views

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/flash"
	"github.com/cicadalabsmv/cicadel/pkg/forms"
	"github.com/cicadalabsmv/cicadel/pkg/forms/model"
	"github.com/cicadalabsmv/cicadel/pkg/htmx"
	"github.com/cicadalabsmv/cicadel/internal/gormquery"
	"github.com/cicadalabsmv/cicadel/pkg/paginate"
	"github.com/cicadalabsmv/cicadel/pkg/pgsearch"
	"github.com/cicadalabsmv/cicadel/pkg/response"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
	"github.com/cicadalabsmv/cicadel/pkg/ui/kit"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"github.com/cicadalabsmv/cicadel/pkg/workflows"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/schema"
)

const (
	defaultResourcePerPage    = 25
	defaultResourceMaxPerPage = 100
	maxResourcePerPageLimit   = 1000
	maxSearchRunes            = 200
	maxSearchTerms            = 10
)

var (
	slugPattern       = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)
	namespacePattern  = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)
	escapeLikePattern = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	errBadRequest     = errors.New("views: invalid list request")
)

type resourceRequestKey struct{}

// Action declares a custom POST-only member or collection action on a Resource[T].
type Action[T any] struct {
	// Name is the lower-case slug used in the route path and name (<ns>:action:<name>).
	Name string
	// Label is the button text. Defaults to Name.
	Label string
	// Tone controls the button/confirm styling.
	Tone kit.Tone
	// Confirm, when non-empty, renders a zero-JS kit.ConfirmAction prompt.
	Confirm string
	// Flash is the optional success flash message stored after commit.
	Flash string
	// Permission optionally overrides the Operation passed to Policy when
	// Authorize is nil (defaults to ActionUpdate).
	Permission Operation
	// Authorize optionally overrides the resource Policy for this action.
	Authorize func(*http.Request, *T) bool
	// Run executes inside database.Atomic with the FOR UPDATE-locked object (or
	// nil for Collection actions). Returning an error rolls back.
	Run func(context.Context, *gorm.DB, *T) error
	// Collection marks this as a collection-level action (POST {prefix}/actions/{name})
	// instead of a member action (POST {prefix}/{id}/{name}).
	Collection bool
	// SuccessURL optionally overrides the redirect target after commit.
	SuccessURL func(*http.Request, *T) string
	// Workflow attaches optional requirement metadata to this action's route.
	Workflow *workflows.Spec
}

// ActionState describes a permitted action rendered for Tier 2 overrides.
type ActionState struct {
	Name    string
	Label   string
	URL     string
	Tone    kit.Tone
	Confirm string
}

// ListContext carries the full state of a Resource list request for Tier 2
// RenderList overrides.
type ListContext[T any] struct {
	Page      paginate.Page[T]
	Items     []*T
	Search    string
	Order     string
	Filters   []kit.FilterOption
	Columns   []kit.Column
	CanCreate bool
	CreateURL string
	CSRFToken string
	Messages  []flash.Message
	Actions   []ActionState

	res           *Resource[T]
	relatedLabels map[string]map[string]string
}

// DetailURL returns the detail page URL for obj.
func (c ListContext[T]) DetailURL(obj *T) string {
	return c.res.detailURL(obj)
}

// EditURL returns the edit page URL for obj.
func (c ListContext[T]) EditURL(obj *T) string {
	return c.res.editURL(obj)
}

// DeleteURL returns the delete confirmation URL for obj.
func (c ListContext[T]) DeleteURL(obj *T) string {
	return c.res.deleteURL(obj)
}

// DisplayValue returns the formatted display string for fieldName on obj,
// including batch-loaded Related labels and Choice labels.
func (c ListContext[T]) DisplayValue(fieldName string, obj *T) string {
	return c.res.displayFieldByName(context.Background(), fieldName, obj, c.relatedLabels)
}

// DetailContext carries the full state of a Resource detail or delete-confirm
// request for Tier 2 RenderDetail / RenderDelete overrides.
type DetailContext[T any] struct {
	Object    *T
	ID        string
	CanEdit   bool
	CanDelete bool
	EditURL   string
	DeleteURL string
	ListURL   string
	Version   string
	CSRFToken string
	Messages  []flash.Message
	Items     []kit.DetailItem
	Actions   []ActionState

	res           *Resource[T]
	relatedLabels map[string]map[string]string
}

// DisplayValue returns the formatted display string for fieldName on Object.
func (c DetailContext[T]) DisplayValue(fieldName string) string {
	return c.res.displayFieldByName(context.Background(), fieldName, c.Object, c.relatedLabels)
}

// FormContext carries the full state of a Resource create or update form for
// Tier 2 RenderForm overrides.
type FormContext[T any] struct {
	State     FormState[T]
	IsEdit    bool
	ActionURL string
	CancelURL string
	ListURL   string
	CSRFToken string
	Messages  []flash.Message
}

// ResourceConfig configures a declarative fail-closed web CRUD resource for T.
type ResourceConfig[T any] struct {
	DB        *gorm.DB
	Shell     kit.ShellConfig
	CSRFToken func(context.Context) string
	Prefix    string
	Namespace string
	Title     string
	Singular  string
	Param     string
	// VersionField names an editable int or int64 model field used for
	// optimistic locking across updates, deletes, and custom actions.
	VersionField string
	Preload      []string
	Scope        Scope
	Policy       Policy[T]
	Authorize    func(*http.Request, Operation, *T) bool
	Fields       []Field
	// DefaultOrder sets the default list ordering as a single field or a
	// comma-separated list of fields (for example "-pinned,name" or "-created_at").
	// Each token accepts a field name, input name, or database column name with an
	// optional "-" prefix for descending order. Defaults to primary key ascending.
	DefaultOrder  string
	PerPage       int
	MaxPerPage    int
	Search        pgsearch.Vector
	SearchOptions pgsearch.Options
	SearchHook    func(*http.Request, *gorm.DB, string) *gorm.DB
	Seed          func(*http.Request) T
	// BeforeSave runs inside the save transaction before inserting or updating T.
	// Validation errors must be returned as forms/model.Errors (for example
	// model.Errors{"field": "message"} or model.Errors{"": "form error"}), which
	// renders HTTP 422 field/form errors on HTML forms and bridged JSON APIs;
	// any other non-nil error is treated as an unexpected internal failure
	// (HTTP 500) and rolls back the transaction.
	BeforeSave      func(context.Context, *gorm.DB, *T) error
	AfterSave       func(context.Context, *gorm.DB, *T) error
	BeforeDelete    func(context.Context, *gorm.DB, *T) error
	Actions         []Action[T]
	FlashCreate     string
	FlashUpdate     string
	FlashDelete     string
	LoginURL        string
	IsAuthenticated func(*http.Request) bool
	ItemLabel       func(*T) string

	// Tier 1 slot hooks
	ListItem    func(*http.Request, *T) ui.Content
	Card        func(*http.Request, *T) ui.Content
	DetailExtra func(*http.Request, *T) ui.Content

	// Tier 2 view overrides
	RenderList   func(http.ResponseWriter, *http.Request, ListContext[T]) error
	RenderDetail func(http.ResponseWriter, *http.Request, DetailContext[T]) error
	RenderForm   func(http.ResponseWriter, *http.Request, int, FormContext[T]) error
	RenderDelete func(http.ResponseWriter, *http.Request, DetailContext[T]) error

	// Workflow attaches optional requirement metadata propagated onto routes
	// generated by Resource[T].Routes().
	Workflow *workflows.Spec
}

type resolvedField struct {
	spec       Field
	schema     *schema.Field
	input      string
	label      string
	widget     string
	isDateTime bool
}

type defaultOrderClause struct {
	field *schema.Field
	desc  bool
}

// Resource is a validated, immutable declarative CRUD web resource for model T.
type Resource[T any] struct {
	cfg           ResourceConfig[T]
	schema        *schema.Schema
	pk            *schema.Field
	parsePK       func(string) (any, bool)
	versionField  *schema.Field
	baseForm      *model.Form[T]
	fields        []resolvedField
	fieldsByName  map[string]resolvedField
	listFields    []resolvedField
	detailFields  []resolvedField
	createFields  []Field
	updateFields  []Field
	searchFields  []resolvedField
	filterFields  []resolvedField
	sortableByKey map[string]resolvedField
	defaultOrder  []defaultOrderClause
	hasPGSearch   bool
	perPage       int
	maxPerPage    int
	prefix        string
	listURL       string
	param         string
	title         string
	singular      string
	policy        Policy[T]
	actions       []Action[T]
	routes        []urls.Route
}

// NewResource validates cfg fail-closed and constructs a *Resource[T].
//
// When cfg.DB is nil (offline introspection commands such as routes, describe,
// and openapi), NewResource validates the model schema and field allowlist and
// constructs routes and metadata without connecting to PostgreSQL; serving any
// HTTP request on a nil-DB resource fails closed with HTTP 503.
func NewResource[T any](cfg ResourceConfig[T]) (*Resource[T], error) {
	s, pk, err := parseResourceModel[T](cfg.DB)
	if err != nil {
		return nil, fmt.Errorf("views.NewResource: %w", err)
	}
	if cfg.Scope == nil {
		return nil, fmt.Errorf("views.NewResource: Scope is required")
	}
	if cfg.Policy == nil && cfg.Authorize == nil {
		return nil, fmt.Errorf("views.NewResource: Policy or Authorize is required")
	}
	policy := combinePolicies(cfg.Policy, cfg.Authorize)

	if cfg.Prefix == "" || !strings.HasPrefix(cfg.Prefix, "/") || !response.LocalPath(cfg.Prefix) {
		return nil, fmt.Errorf("views.NewResource: Prefix %q must be a local path starting with /", cfg.Prefix)
	}
	prefix := strings.TrimRight(cfg.Prefix, "/")
	listURL := prefix + "/"

	if !namespacePattern.MatchString(cfg.Namespace) {
		return nil, fmt.Errorf("views.NewResource: invalid Namespace %q", cfg.Namespace)
	}

	needsTier0CSRF := cfg.RenderForm == nil || cfg.RenderDelete == nil ||
		(len(cfg.Actions) > 0 && (cfg.RenderList == nil || cfg.RenderDetail == nil))
	if cfg.DB != nil && needsTier0CSRF && cfg.CSRFToken == nil {
		return nil, fmt.Errorf("views.NewResource: CSRFToken is required for default UI rendering")
	}

	if cfg.LoginURL != "" {
		if !response.LocalPath(cfg.LoginURL) {
			return nil, fmt.Errorf("views.NewResource: LoginURL %q must be a local path", cfg.LoginURL)
		}
		if cfg.IsAuthenticated == nil {
			return nil, fmt.Errorf("views.NewResource: IsAuthenticated is required when LoginURL is set")
		}
	}

	param := cfg.Param
	if param == "" {
		param = "id"
	}
	title := cfg.Title
	if title == "" {
		title = cfg.Namespace
	}
	singular := cfg.Singular
	if singular == "" {
		singular = title
	}

	if cfg.FlashCreate == "" {
		cfg.FlashCreate = singular + " created."
	}
	if cfg.FlashUpdate == "" {
		cfg.FlashUpdate = singular + " updated."
	}
	if cfg.FlashDelete == "" {
		cfg.FlashDelete = singular + " deleted."
	}
	for _, msg := range []string{cfg.FlashCreate, cfg.FlashUpdate, cfg.FlashDelete} {
		if err := validateFlashText(msg); err != nil {
			return nil, fmt.Errorf("views.NewResource: %w", err)
		}
	}

	var versionField *schema.Field
	if cfg.VersionField != "" {
		vf := s.FieldsByName[cfg.VersionField]
		if vf == nil || !isVersionFieldType(vf.FieldType) || vf.PrimaryKey || vf.DBName == "" || vf.AutoCreateTime != 0 || vf.AutoUpdateTime != 0 || !vf.Creatable || !vf.Updatable {
			return nil, fmt.Errorf("views.NewResource: version field %q must be an editable int or int64 column", cfg.VersionField)
		}
		versionField = vf
	}

	if len(cfg.Fields) == 0 {
		return nil, fmt.Errorf("views.NewResource: Fields must be non-empty")
	}

	for _, rel := range cfg.Preload {
		if rel == "" || strings.ContainsAny(rel, " \t\r\n") {
			return nil, fmt.Errorf("views.NewResource: invalid Preload relation %q", rel)
		}
	}

	hasPGSearch := cfg.Search.TSVectorColumn != "" || len(cfg.Search.Columns) > 0
	if hasPGSearch {
		if _, err := pgsearch.Match(cfg.Search, "probe", cfg.SearchOptions); err != nil && !errors.Is(err, pgsearch.ErrEmptyQuery) {
			return nil, fmt.Errorf("views.NewResource: invalid Search vector: %w", err)
		}
	}

	perPage := cfg.PerPage
	if perPage == 0 {
		perPage = defaultResourcePerPage
	}
	maxPerPage := cfg.MaxPerPage
	if maxPerPage == 0 {
		maxPerPage = max(defaultResourceMaxPerPage, perPage)
	}
	if perPage < 1 || perPage > maxResourcePerPageLimit || maxPerPage < perPage || maxPerPage > maxResourcePerPageLimit {
		return nil, fmt.Errorf("views.NewResource: invalid PerPage/MaxPerPage")
	}
	probeReq, _ := http.NewRequest(http.MethodGet, "/", nil)
	if _, err := paginate.Parse(probeReq, paginate.Options{PerPage: perPage, MaxPerPage: maxPerPage, Param: "page"}); err != nil {
		return nil, fmt.Errorf("views.NewResource: %w", err)
	}

	cfg.Preload = slices.Clone(cfg.Preload)
	cfg.Search.Columns = slices.Clone(cfg.Search.Columns)
	cfg.Shell.Nav = slices.Clone(cfg.Shell.Nav)
	cfg.Shell.AccountNav = slices.Clone(cfg.Shell.AccountNav)
	cfg.Workflow = workflows.CloneSpec(cfg.Workflow)

	res := &Resource[T]{
		cfg:           cfg,
		schema:        s,
		pk:            pk,
		parsePK:       compilePrimaryKeyParser(pk),
		versionField:  versionField,
		fieldsByName:  map[string]resolvedField{},
		sortableByKey: map[string]resolvedField{},
		hasPGSearch:   hasPGSearch,
		perPage:       perPage,
		maxPerPage:    maxPerPage,
		prefix:        prefix,
		listURL:       listURL,
		param:         param,
		title:         title,
		singular:      singular,
		policy:        policy,
	}

	seenNames := map[string]bool{}
	seenInputs := map[string]bool{}
	var modelFields []model.Field

	for _, rawSpec := range cfg.Fields {
		if rawSpec.Name == "" {
			return nil, fmt.Errorf("views.NewResource: field Name is required")
		}
		if seenNames[rawSpec.Name] {
			return nil, fmt.Errorf("views.NewResource: duplicate field %q", rawSpec.Name)
		}
		seenNames[rawSpec.Name] = true

		sf := s.FieldsByName[rawSpec.Name]
		if sf == nil || sf.DBName == "" || s.FieldsByDBName[sf.DBName] != sf {
			return nil, fmt.Errorf("views.NewResource: unknown model field %q", rawSpec.Name)
		}
		if err := validateWidget(rawSpec.Widget); err != nil {
			return nil, fmt.Errorf("views.NewResource: field %q: %w", rawSpec.Name, err)
		}
		if rawSpec.MaxRunes < 0 {
			return nil, fmt.Errorf("views.NewResource: field %q MaxRunes must be >= 0", rawSpec.Name)
		}

		spec := rawSpec
		spec.Choices = slices.Clone(rawSpec.Choices)
		if spec.Input == "" {
			spec.Input = sf.DBName
		}
		if spec.Input == "_version" {
			return nil, fmt.Errorf("views.NewResource: field %q Input cannot be _version", spec.Name)
		}
		if seenInputs[spec.Input] {
			return nil, fmt.Errorf("views.NewResource: duplicate field input %q", spec.Input)
		}
		seenInputs[spec.Input] = true

		if spec.Label == "" {
			spec.Label = spec.Name
		}

		if spec.Related != nil {
			if spec.Related.err != nil {
				return nil, fmt.Errorf("views.NewResource: field %q: %w", spec.Name, spec.Related.err)
			}
			if len(spec.Choices) > 0 {
				return nil, fmt.Errorf("views.NewResource: field %q cannot set both Choices and Related", spec.Name)
			}
			if err := spec.Related.backend.keyCompatible(sf); err != nil {
				return nil, fmt.Errorf("views.NewResource: %w", err)
			}
		}

		if spec.ReadOnly {
			if spec.Required {
				return nil, fmt.Errorf("views.NewResource: read-only field %q cannot be required", spec.Name)
			}
			if len(spec.Choices) > 0 {
				return nil, fmt.Errorf("views.NewResource: read-only field %q cannot set Choices", spec.Name)
			}
		}

		if spec.Searchable && fieldDataType(sf) != schema.String {
			return nil, fmt.Errorf("views.NewResource: searchable field %q must be a string column", spec.Name)
		}

		if spec.Filterable {
			if spec.Input == "q" || spec.Input == "o" || spec.Input == "page" {
				return nil, fmt.Errorf("views.NewResource: filterable field %q input %q collides with reserved query param", spec.Name, spec.Input)
			}
			dt := fieldDataType(sf)
			switch dt {
			case schema.Bool, schema.Int, schema.Uint, schema.Float, schema.String:
			default:
				return nil, fmt.Errorf("views.NewResource: filterable field %q must be a bool, number or string column", spec.Name)
			}
			if dt != schema.Bool && len(spec.Choices) == 0 && spec.Related == nil {
				return nil, fmt.Errorf("views.NewResource: filterable field %q requires Choices, Related, or bool column", spec.Name)
			}
		}

		widget := spec.Widget
		if widget == "" {
			if len(spec.Choices) > 0 || spec.Related != nil {
				widget = "select"
			} else {
				widget = inferWidget(sf)
			}
		}
		spec.Widget = widget
		if spec.Step == "" {
			spec.Step = inferStep(sf, widget)
		}

		rf := resolvedField{
			spec:       spec,
			schema:     sf,
			input:      spec.Input,
			label:      spec.Label,
			widget:     widget,
			isDateTime: isTimeFieldType(sf.FieldType) && (widget == "date" || widget == "datetime-local"),
		}
		res.fields = append(res.fields, rf)
		res.fieldsByName[spec.Name] = rf

		if spec.InList {
			res.listFields = append(res.listFields, rf)
		}
		if spec.InDetail {
			res.detailFields = append(res.detailFields, rf)
		}
		if spec.Searchable {
			res.searchFields = append(res.searchFields, rf)
		}
		if spec.Filterable {
			res.filterFields = append(res.filterFields, rf)
		}
		if spec.Sortable {
			res.sortableByKey[spec.Input] = rf
			res.sortableByKey[spec.Name] = rf
		}

		if !spec.ReadOnly {
			mf := model.Field{
				Name:     spec.Name,
				Input:    spec.Input,
				Required: spec.Required,
				MaxRunes: spec.MaxRunes,
				Parse:    spec.Parse,
				Check:    spec.Check,
			}
			if mf.Parse == nil && rf.isDateTime {
				mf.Parse = compileDateTimeParser(sf.FieldType, widget)
			}
			if len(spec.Choices) > 0 {
				allowedChoices := make(map[string]struct{}, len(spec.Choices))
				for _, ch := range spec.Choices {
					allowedChoices[ch.Value] = struct{}{}
				}
				prevCheck := mf.Check
				inputName := spec.Input
				isReq := spec.Required
				mf.Check = func(ctx context.Context, tx *gorm.DB, value any) error {
					raw := formatValue(value)
					if !isReq && raw == "" {
						if prevCheck != nil {
							return prevCheck(ctx, tx, value)
						}
						return nil
					}
					if _, ok := allowedChoices[raw]; !ok {
						return model.Errors{inputName: "Select an available choice."}
					}
					if prevCheck != nil {
						return prevCheck(ctx, tx, value)
					}
					return nil
				}
			}
			if spec.Related != nil {
				rel := spec.Related.backend
				prevCheck := mf.Check
				inputName := spec.Input
				isReq := spec.Required
				mf.Check = func(ctx context.Context, tx *gorm.DB, value any) error {
					rv := reflect.ValueOf(value)
					if !isReq && rv.IsValid() && rv.Kind() == reflect.Pointer && rv.IsNil() {
						if prevCheck != nil {
							return prevCheck(ctx, tx, value)
						}
						return nil
					}
					req, _ := ctx.Value(resourceRequestKey{}).(*http.Request)
					if req == nil {
						return errors.New("views.Resource: missing request context for related check")
					}
					if err := rel.check(req, tx, inputName, value); err != nil {
						return err
					}
					if prevCheck != nil {
						return prevCheck(ctx, tx, value)
					}
					return nil
				}
			}
			modelFields = append(modelFields, mf)
			res.createFields = append(res.createFields, spec)
		}
		res.updateFields = append(res.updateFields, spec)
	}

	if len(modelFields) == 0 {
		return nil, fmt.Errorf("views.NewResource: at least one editable field is required")
	}

	// Fallback when InList / InDetail are omitted on all fields: show all non-hidden fields.
	if len(res.listFields) == 0 {
		for _, rf := range res.fields {
			if rf.widget != "hidden" {
				res.listFields = append(res.listFields, rf)
			}
		}
	}
	if len(res.detailFields) == 0 {
		for _, rf := range res.fields {
			if rf.widget != "hidden" {
				res.detailFields = append(res.detailFields, rf)
			}
		}
	}

	res.defaultOrder = []defaultOrderClause{{field: pk}}
	if cfg.DefaultOrder != "" {
		rawTokens := strings.Split(cfg.DefaultOrder, ",")
		orderClauses := make([]defaultOrderClause, 0, len(rawTokens))
		seenOrderFields := make(map[*schema.Field]bool, len(rawTokens))
		for _, rawToken := range rawTokens {
			token := strings.TrimSpace(rawToken)
			if token == "" {
				return nil, fmt.Errorf("views.NewResource: empty DefaultOrder field in %q", cfg.DefaultOrder)
			}
			name, desc := strings.CutPrefix(token, "-")
			if name == "" {
				return nil, fmt.Errorf("views.NewResource: unknown DefaultOrder field %q", token)
			}
			var orderField *schema.Field
			if rf, ok := res.sortableByKey[name]; ok {
				orderField = rf.schema
			} else if sf := s.FieldsByName[name]; sf != nil && sf.DBName != "" && s.FieldsByDBName[sf.DBName] == sf {
				orderField = sf
			} else if sf := s.FieldsByDBName[name]; sf != nil && sf.DBName != "" {
				orderField = sf
			}
			if orderField == nil {
				return nil, fmt.Errorf("views.NewResource: unknown DefaultOrder field %q", token)
			}
			if seenOrderFields[orderField] {
				return nil, fmt.Errorf("views.NewResource: duplicate DefaultOrder field %q", token)
			}
			seenOrderFields[orderField] = true
			orderClauses = append(orderClauses, defaultOrderClause{field: orderField, desc: desc})
		}
		res.defaultOrder = orderClauses
	}

	modelCfg := model.Config[T]{
		VersionField: cfg.VersionField,
		Fields:       modelFields,
		BeforeSave:   cfg.BeforeSave,
		AfterSave:    cfg.AfterSave,
	}
	formDB := cfg.DB
	if formDB == nil {
		offlineDB, offlineErr := database.Offline()
		if offlineErr != nil {
			return nil, fmt.Errorf("views.NewResource: %w", offlineErr)
		}
		formDB = offlineDB
	}
	baseForm, err := model.New[T](formDB, modelCfg)
	if err != nil {
		return nil, fmt.Errorf("views.NewResource: %w", err)
	}
	if cfg.DB != nil {
		res.baseForm = baseForm
	}

	seenActions := map[string]bool{}
	for _, rawAct := range cfg.Actions {
		act := rawAct
		if !slugPattern.MatchString(act.Name) {
			return nil, fmt.Errorf("views.NewResource: action name %q must be a lower-case slug", act.Name)
		}
		if act.Name == "new" || act.Name == "edit" || act.Name == "delete" || act.Name == "actions" {
			return nil, fmt.Errorf("views.NewResource: action name %q is reserved", act.Name)
		}
		if seenActions[act.Name] {
			return nil, fmt.Errorf("views.NewResource: duplicate action %q", act.Name)
		}
		seenActions[act.Name] = true
		if act.Run == nil {
			return nil, fmt.Errorf("views.NewResource: action %q requires Run", act.Name)
		}
		if err := validateFlashText(act.Flash); err != nil {
			return nil, fmt.Errorf("views.NewResource: action %q: %w", act.Name, err)
		}
		switch act.Tone {
		case "", kit.ToneNeutral, kit.ToneBrand, kit.ToneSuccess, kit.ToneWarning, kit.ToneDanger:
		default:
			return nil, fmt.Errorf("views.NewResource: action %q has unknown tone %q", act.Name, act.Tone)
		}
		if act.Label == "" {
			act.Label = act.Name
		}
		if act.Tone == "" {
			act.Tone = kit.ToneNeutral
		}
		act.Workflow = workflows.CloneSpec(act.Workflow)
		res.actions = append(res.actions, act)
	}

	res.routes = res.buildRoutes()
	return res, nil
}

// Routes returns the compiled []urls.Route for this resource.
func (r *Resource[T]) Routes() []urls.Route {
	if r == nil {
		return nil
	}
	out := make([]urls.Route, len(r.routes))
	for i, rt := range r.routes {
		rt.Workflow = workflows.CloneSpec(rt.Workflow)
		out[i] = rt
	}
	return out
}

// Config returns a defensive copy of the resolved ResourceConfig[T] for r,
// including resolved field defaults, effective combined Policy, and cloned
// slices so bridges and callers cannot mutate resource state.
func (r *Resource[T]) Config() ResourceConfig[T] {
	if r == nil {
		return ResourceConfig[T]{}
	}
	cfg := r.cfg
	cfg.Prefix = r.prefix
	cfg.Title = r.title
	cfg.Singular = r.singular
	cfg.Param = r.param
	cfg.PerPage = r.perPage
	cfg.MaxPerPage = r.maxPerPage
	cfg.Policy = r.policy
	cfg.Authorize = nil
	cfg.Fields = r.Fields()
	cfg.Preload = slices.Clone(r.cfg.Preload)
	cfg.Actions = make([]Action[T], len(r.actions))
	for i, act := range r.actions {
		act.Workflow = workflows.CloneSpec(act.Workflow)
		cfg.Actions[i] = act
	}
	cfg.Shell.Nav = slices.Clone(r.cfg.Shell.Nav)
	cfg.Shell.AccountNav = slices.Clone(r.cfg.Shell.AccountNav)
	cfg.Search.Columns = slices.Clone(r.cfg.Search.Columns)
	cfg.Workflow = workflows.CloneSpec(r.cfg.Workflow)
	return cfg
}

// Spec returns a defensive copy of the resolved ResourceConfig[T] for r.
// It is an alias for Config.
func (r *Resource[T]) Spec() ResourceConfig[T] {
	return r.Config()
}

// Fields returns a defensive copy of the resolved allowlisted []Field descriptors.
func (r *Resource[T]) Fields() []Field {
	if r == nil || len(r.fields) == 0 {
		return nil
	}
	out := make([]Field, len(r.fields))
	for i, rf := range r.fields {
		spec := rf.spec
		spec.Choices = slices.Clone(spec.Choices)
		out[i] = spec
	}
	return out
}

// Scope returns the resource's fail-closed query Scope.
func (r *Resource[T]) Scope() Scope {
	if r == nil {
		return nil
	}
	return r.cfg.Scope
}

// Policy returns the resource's effective fail-closed Policy[T].
func (r *Resource[T]) Policy() Policy[T] {
	if r == nil {
		return nil
	}
	return r.policy
}

// DB returns the resource's *gorm.DB handle.
func (r *Resource[T]) DB() *gorm.DB {
	if r == nil {
		return nil
	}
	return r.cfg.DB
}

func parseResourceModel[T any](db *gorm.DB) (*schema.Schema, *schema.Field, error) {
	if db != nil {
		return parseModel[T](db)
	}
	if reflect.TypeFor[T]().Kind() != reflect.Struct {
		return nil, nil, fmt.Errorf("views: model type must be a struct")
	}
	s, err := schema.Parse(new(T), &sync.Map{}, schema.NamingStrategy{})
	if err != nil {
		return nil, nil, err
	}
	if len(s.PrimaryFields) != 1 {
		return nil, nil, fmt.Errorf("views: model requires exactly one primary key")
	}
	pk := s.PrimaryFields[0]
	switch pk.FieldType.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.String:
	default:
		return nil, nil, fmt.Errorf("views: unsupported primary key type %s", pk.FieldType)
	}
	return s, pk, nil
}

func (r *Resource[T]) requireDB(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if r.cfg.DB == nil {
			response.Error(w, http.StatusServiceUnavailable)
			return
		}
		next(w, req)
	}
}

func (r *Resource[T]) buildRoutes() []urls.Route {
	ns := r.cfg.Namespace
	idSeg := "/{" + r.param + "}"

	attach := func(rt urls.Route, base *workflows.Spec) urls.Route {
		if base == nil {
			return rt
		}
		spec := base.Clone()
		if spec.Method == "" {
			spec.Method = rt.Method
		}
		if spec.Path == "" {
			spec.Path = rt.Path
		}
		if spec.RouteName == "" {
			spec.RouteName = rt.Name
		}
		return urls.WithWorkflow(rt, spec)
	}

	routes := []urls.Route{
		attach(urls.Path(http.MethodGet, r.listURL, ns+":list", r.requireDB(r.handleList())), r.cfg.Workflow),
		attach(urls.Path(http.MethodGet, r.prefix+"/new", ns+":new", r.requireDB(r.handleCreate())), r.cfg.Workflow),
		attach(urls.Path(http.MethodPost, r.prefix+"/new", ns+":create", r.requireDB(r.handleCreate())), r.cfg.Workflow),
	}
	for _, act := range r.actions {
		if act.Collection {
			wf := act.Workflow
			if wf == nil {
				wf = r.cfg.Workflow
			}
			routes = append(routes, attach(urls.Path(http.MethodPost, r.prefix+"/actions/"+act.Name, ns+":action:"+act.Name, r.requireDB(r.handleCollectionAction(act))), wf))
		}
	}
	routes = append(routes,
		attach(urls.Path(http.MethodGet, r.prefix+idSeg, ns+":detail", r.requireDB(r.handleDetail())), r.cfg.Workflow),
		attach(urls.Path(http.MethodGet, r.prefix+idSeg+"/edit", ns+":edit", r.requireDB(r.handleUpdate())), r.cfg.Workflow),
		attach(urls.Path(http.MethodPost, r.prefix+idSeg+"/edit", ns+":update", r.requireDB(r.handleUpdate())), r.cfg.Workflow),
		attach(urls.Path(http.MethodGet, r.prefix+idSeg+"/delete", ns+":delete_confirm", r.requireDB(r.handleDeleteConfirm())), r.cfg.Workflow),
		attach(urls.Path(http.MethodPost, r.prefix+idSeg+"/delete", ns+":delete", r.requireDB(r.handleDelete())), r.cfg.Workflow),
	)
	for _, act := range r.actions {
		if !act.Collection {
			wf := act.Workflow
			if wf == nil {
				wf = r.cfg.Workflow
			}
			routes = append(routes, attach(urls.Path(http.MethodPost, r.prefix+idSeg+"/"+act.Name, ns+":action:"+act.Name, r.requireDB(r.handleMemberAction(act))), wf))
		}
	}
	return routes
}

func combinePolicies[T any](p Policy[T], auth func(*http.Request, Operation, *T) bool) Policy[T] {
	return PolicyFunc[T](func(r *http.Request, op Operation, obj *T) bool {
		if p != nil && !p.Allows(r, op, obj) {
			return false
		}
		if auth != nil && !auth(r, op, obj) {
			return false
		}
		return p != nil || auth != nil
	})
}

func (r *Resource[T]) deny(w http.ResponseWriter, req *http.Request) {
	if r.cfg.LoginURL != "" && r.cfg.IsAuthenticated != nil && !r.cfg.IsAuthenticated(req) {
		w.Header().Add("Vary", "HX-Request")
		w.Header().Set("Cache-Control", "no-store")
		if htmx.IsRequest(req) {
			target := ""
			if current, err := url.Parse(req.Header.Get("HX-Current-URL")); err == nil && current.Host != "" && current.Host == req.Host {
				target = current.RequestURI()
			} else if req.Method == http.MethodGet || req.Method == http.MethodHead {
				target = req.URL.RequestURI()
			}
			_ = htmx.Redirect(w, loginURLWithNext(r.cfg.LoginURL, target))
			return
		}
		target := ""
		if req.Method == http.MethodGet || req.Method == http.MethodHead {
			target = req.URL.RequestURI()
		}
		_ = response.Redirect(w, req, loginURLWithNext(r.cfg.LoginURL, target))
		return
	}
	response.Error(w, http.StatusForbidden)
}

func loginURLWithNext(loginURL, next string) string {
	if next == "" || next == "/" || !response.LocalPath(next) {
		return loginURL
	}
	u, err := url.Parse(loginURL)
	if err != nil {
		return loginURL
	}
	q := u.Query()
	q.Set("next", next)
	u.RawQuery = q.Encode()
	return u.String()
}

func (r *Resource[T]) redirectSuccess(w http.ResponseWriter, req *http.Request, target string) {
	if !response.LocalPath(target) {
		response.Error(w, http.StatusInternalServerError)
		return
	}
	w.Header().Add("Vary", "HX-Request")
	if htmx.IsRequest(req) {
		if err := htmx.Redirect(w, target); err != nil {
			response.Error(w, http.StatusInternalServerError)
		}
		return
	}
	if err := response.Redirect(w, req, target); err != nil {
		response.Error(w, http.StatusInternalServerError)
	}
}

func (r *Resource[T]) csrfToken(ctx context.Context) string {
	if r.cfg.CSRFToken == nil {
		return ""
	}
	return r.cfg.CSRFToken(ctx)
}

func (r *Resource[T]) scopedQuery(req *http.Request, db *gorm.DB, preload bool) *gorm.DB {
	q := r.cfg.Scope(req, gormquery.New(req.Context(), db).Model(new(T)))
	if q == nil {
		return nil
	}
	if preload {
		for _, rel := range r.cfg.Preload {
			q = q.Preload(rel)
		}
	}
	return q
}

func (r *Resource[T]) pkString(ctx context.Context, obj *T) string {
	if obj == nil {
		return ""
	}
	v, _ := r.pk.ValueOf(ctx, reflect.ValueOf(obj))
	return formatValue(v)
}

func (r *Resource[T]) detailURL(obj *T) string {
	id := r.pkString(context.Background(), obj)
	if id == "" {
		return ""
	}
	return r.prefix + "/" + url.PathEscape(id)
}

func (r *Resource[T]) editURL(obj *T) string {
	d := r.detailURL(obj)
	if d == "" {
		return ""
	}
	return d + "/edit"
}

func (r *Resource[T]) deleteURL(obj *T) string {
	d := r.detailURL(obj)
	if d == "" {
		return ""
	}
	return d + "/delete"
}

func (r *Resource[T]) itemHeading(ctx context.Context, obj *T, relLabels map[string]map[string]string) string {
	if r.cfg.ItemLabel != nil {
		if lbl := strings.TrimSpace(r.cfg.ItemLabel(obj)); lbl != "" {
			return lbl
		}
	}
	for _, rf := range r.detailFields {
		if rf.schema.PrimaryKey {
			continue
		}
		if text := r.formatResolvedField(ctx, rf, obj, relLabels); text != "" {
			return text
		}
	}
	if id := r.pkString(ctx, obj); id != "" {
		return r.singular + " #" + id
	}
	return r.singular
}

func (r *Resource[T]) actionAllowed(req *http.Request, act Action[T], obj *T) bool {
	if act.Authorize != nil {
		return act.Authorize(req, obj)
	}
	op := act.Permission
	if op == "" {
		op = ActionUpdate
	}
	return r.policy.Allows(req, op, obj)
}

func (r *Resource[T]) handleList() http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet && req.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			response.Error(w, http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		if !r.policy.Allows(req, ActionList, nil) {
			r.deny(w, req)
			return
		}

		q := r.scopedQuery(req, r.cfg.DB, true)
		if q == nil {
			response.Error(w, http.StatusInternalServerError)
			return
		}

		queryVals := req.URL.Query()
		search, err := singleQueryParam(queryVals, "q")
		if err != nil {
			response.Error(w, http.StatusBadRequest)
			return
		}
		q, search, err = r.applySearch(req, q, search)
		if err != nil {
			if errors.Is(err, errBadRequest) {
				response.Error(w, http.StatusBadRequest)
			} else {
				response.Error(w, http.StatusInternalServerError)
			}
			return
		}

		filters := make([]kit.FilterOption, 0, len(r.filterFields))
		for _, ff := range r.filterFields {
			selected, err := singleQueryParam(queryVals, ff.input)
			if err != nil {
				response.Error(w, http.StatusBadRequest)
				return
			}
			var choices []forms.Choice
			var hasMore bool
			if ff.spec.Related != nil {
				choices, hasMore, err = ff.spec.Related.backend.choices(req, r.cfg.DB)
				if err != nil {
					response.Error(w, http.StatusInternalServerError)
					return
				}
			} else if len(ff.spec.Choices) > 0 {
				choices = append([]forms.Choice(nil), ff.spec.Choices...)
			} else {
				choices = []forms.Choice{{Value: "true", Label: "Yes"}, {Value: "false", Label: "No"}}
			}
			filters = append(filters, kit.FilterOption{
				Name:    ff.input,
				Label:   ff.label,
				Value:   selected,
				Choices: choices,
			})
			if selected == "" {
				continue
			}
			allowedChoice := slices.ContainsFunc(choices, func(c forms.Choice) bool { return c.Value == selected })
			if !allowedChoice && ff.spec.Related != nil && hasMore {
				lbl, ok, lerr := ff.spec.Related.backend.label(req, r.cfg.DB, selected)
				if lerr != nil {
					response.Error(w, http.StatusInternalServerError)
					return
				}
				if ok {
					allowedChoice = true
					filters[len(filters)-1].Choices = append([]forms.Choice{{Value: selected, Label: lbl}}, choices...)
				}
			}
			if !allowedChoice {
				response.Error(w, http.StatusBadRequest)
				return
			}
			val, convErr := parseFilterValue(ff.schema, selected)
			if convErr != nil {
				response.Error(w, http.StatusBadRequest)
				return
			}
			q = q.Where(clause.Eq{Column: currentColumn(ff.schema), Value: val})
		}

		orderParam, err := singleQueryParam(queryVals, "o")
		if err != nil {
			response.Error(w, http.StatusBadRequest)
			return
		}
		var orderCols []clause.OrderByColumn
		if orderParam != "" {
			name, desc := strings.CutPrefix(orderParam, "-")
			rf, ok := r.sortableByKey[name]
			if !ok {
				response.Error(w, http.StatusBadRequest)
				return
			}
			orderCols = []clause.OrderByColumn{{Column: currentColumn(rf.schema), Desc: desc}}
			if rf.schema != r.pk {
				orderCols = append(orderCols, clause.OrderByColumn{Column: currentColumn(r.pk)})
			}
		} else {
			orderCols = make([]clause.OrderByColumn, 0, len(r.defaultOrder)+1)
			hasPK := false
			for _, oc := range r.defaultOrder {
				orderCols = append(orderCols, clause.OrderByColumn{Column: currentColumn(oc.field), Desc: oc.desc})
				if oc.field == r.pk {
					hasPK = true
				}
			}
			if !hasPK {
				orderCols = append(orderCols, clause.OrderByColumn{Column: currentColumn(r.pk)})
			}
		}
		q = q.Order(clause.OrderBy{Columns: orderCols})

		pageReq, err := paginate.Parse(req, paginate.Options{
			PerPage:    r.perPage,
			MaxPerPage: r.maxPerPage,
			Param:      "page",
		})
		if err != nil {
			if errors.Is(err, paginate.ErrInvalidPage) {
				response.Error(w, http.StatusBadRequest)
			} else {
				response.Error(w, http.StatusInternalServerError)
			}
			return
		}

		page, err := paginate.Query[T](req.Context(), q, pageReq)
		if err != nil {
			switch {
			case errors.Is(err, paginate.ErrInvalidPage):
				response.Error(w, http.StatusBadRequest)
			case errors.Is(err, paginate.ErrPageNotFound):
				response.Error(w, http.StatusNotFound)
			default:
				response.Error(w, http.StatusInternalServerError)
			}
			return
		}

		visible := make([]*T, 0, len(page.Items))
		for i := range page.Items {
			obj := &page.Items[i]
			if r.policy.Allows(req, ActionView, obj) {
				visible = append(visible, obj)
			}
		}

		relLabels, err := r.batchRelatedLabels(req, r.listFields, visible)
		if err != nil {
			response.Error(w, http.StatusInternalServerError)
			return
		}

		columns := make([]kit.Column, 0, len(r.listFields)+1)
		for _, lf := range r.listFields {
			col := kit.Column{
				Key:   lf.input,
				Label: lf.label,
			}
			if lf.spec.Sortable {
				col.Sortable = true
				col.SortURL, col.SortDir = sortQueryURL(queryVals, lf.input, lf.spec.Name, orderParam)
			}
			columns = append(columns, col)
		}

		canCreate := r.policy.Allows(req, ActionCreate, nil)
		csrfTok := r.csrfToken(req.Context())
		var messages []flash.Message
		if !htmx.IsPartial(req) {
			messages, _ = flash.From(req.Context()).Pop(req.Context())
		}

		var collectionActions []ActionState
		var collectionActionViews []resourceActionView
		for _, act := range r.actions {
			if !act.Collection {
				continue
			}
			if !r.actionAllowed(req, act, nil) {
				continue
			}
			actURL := r.prefix + "/actions/" + act.Name
			collectionActions = append(collectionActions, ActionState{
				Name:    act.Name,
				Label:   act.Label,
				URL:     actURL,
				Tone:    act.Tone,
				Confirm: act.Confirm,
			})
			collectionActionViews = append(collectionActionViews, resourceActionView{
				Label:   act.Label,
				URL:     actURL,
				Tone:    act.Tone,
				Confirm: act.Confirm,
			})
		}

		if r.cfg.RenderList != nil {
			lctx := ListContext[T]{
				Page:          page,
				Items:         visible,
				Search:        search,
				Order:         orderParam,
				Filters:       filters,
				Columns:       columns,
				CanCreate:     canCreate,
				CreateURL:     r.prefix + "/new",
				CSRFToken:     csrfTok,
				Messages:      messages,
				Actions:       collectionActions,
				res:           r,
				relatedLabels: relLabels,
			}
			renderSafe(w, func(rw http.ResponseWriter) error {
				return r.cfg.RenderList(rw, req, lctx)
			})
			return
		}

		resultsID := r.cfg.Namespace + "-results"
		hasSearchBar := r.hasSearchEnabled() || len(filters) > 0
		searchBar := kit.SearchFilterBarProps{
			Action:      r.listURL,
			SearchName:  "q",
			SearchValue: search,
			Placeholder: "Search " + strings.ToLower(r.title) + "...",
			Filters:     filters,
			OrderName:   "o",
			OrderValue:  orderParam,
			ResetHref:   r.listURL,
			HXGet:       r.listURL,
			HXTarget:    "#" + resultsID,
			HXPushURL:   "true",
			HXSwap:      "outerHTML",
		}
		pagProps := kit.PaginationFrom(page)
		pagProps.HXTarget = "#" + resultsID
		pagProps.HXSwap = "outerHTML"
		pagProps.HXPushURL = "true"

		data := resourceListPageData{
			Title:        r.title,
			Singular:     r.singular,
			Shell:        r.cfg.Shell,
			CSRFToken:    csrfTok,
			Messages:     messages,
			Scripts:      htmx.ScriptFrom(req.Context()),
			ResultsID:    resultsID,
			HasSearchBar: hasSearchBar,
			SearchBar:    searchBar,
			EmptyTitle:   "No " + strings.ToLower(r.title) + " found",
			EmptyBody:    "Try adjusting your search or filters, or create a new " + strings.ToLower(r.singular) + ".",
			Pagination:   pagProps,
			CanCreate:    canCreate,
			CreateURL:    r.prefix + "/new",
			Actions:      collectionActionViews,
		}

		if r.cfg.Card != nil || r.cfg.ListItem != nil {
			data.UseCardGrid = true
			cards := make([]ui.Content, 0, len(visible))
			for _, obj := range visible {
				if r.cfg.Card != nil {
					cards = append(cards, r.cfg.Card(req, obj))
				} else {
					cards = append(cards, r.cfg.ListItem(req, obj))
				}
			}
			data.Cards = cards
		} else {
			tableCols := append([]kit.Column(nil), columns...)
			tableCols = append(tableCols, kit.Column{Label: "Actions"})
			data.Columns = tableCols
			rows := make([]resourceTableRow, 0, len(visible))
			for _, obj := range visible {
				cells := make([]resourceCell, 0, len(r.listFields))
				for _, lf := range r.listFields {
					cells = append(cells, r.renderCell(req.Context(), lf, obj, relLabels))
				}
				editLink := ""
				if r.policy.Allows(req, ActionUpdate, obj) {
					editLink = r.editURL(obj)
				}
				rows = append(rows, resourceTableRow{
					Cells:     cells,
					DetailURL: r.detailURL(obj),
					EditURL:   editLink,
				})
			}
			data.Rows = rows
		}

		resp := ui.NewResponse(http.StatusOK, ui.Fragment(resourceListPage(data))).
			WithFragment(ui.Fragment(resourceListResults(data)))
		if err := resp.WriteTo(w, req); err != nil && !ui.Committed(err) {
			response.Error(w, http.StatusInternalServerError)
		}
	}
}

func (r *Resource[T]) handleDetail() http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet && req.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			response.Error(w, http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		if !r.policy.Allows(req, ActionView, nil) {
			r.deny(w, req)
			return
		}
		id, ok := r.parsePK(req.PathValue(r.param))
		if !ok {
			response.Error(w, http.StatusNotFound)
			return
		}
		q := r.scopedQuery(req, r.cfg.DB, true)
		if q == nil {
			response.Error(w, http.StatusInternalServerError)
			return
		}
		var obj T
		if err := q.Where(pkEq(r.pk, id)).First(&obj).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				response.Error(w, http.StatusNotFound)
			} else {
				response.Error(w, http.StatusInternalServerError)
			}
			return
		}
		if !r.policy.Allows(req, ActionView, &obj) {
			r.deny(w, req)
			return
		}

		relLabels, err := r.batchRelatedLabels(req, r.detailFields, []*T{&obj})
		if err != nil {
			response.Error(w, http.StatusInternalServerError)
			return
		}

		items := r.buildDetailItems(req.Context(), &obj, relLabels)
		canEdit := r.policy.Allows(req, ActionUpdate, &obj)
		canDelete := r.policy.Allows(req, ActionDelete, &obj)
		editURL := ""
		if canEdit {
			editURL = r.editURL(&obj)
		}
		deleteURL := ""
		if canDelete {
			deleteURL = r.deleteURL(&obj)
		}
		idStr := r.pkString(req.Context(), &obj)
		ver := r.baseForm.Version(req.Context(), &obj)
		csrfTok := r.csrfToken(req.Context())
		messages, _ := flash.From(req.Context()).Pop(req.Context())

		var actionStates []ActionState
		var actionViews []resourceActionView
		for _, act := range r.actions {
			if act.Collection {
				continue
			}
			if !r.actionAllowed(req, act, &obj) {
				continue
			}
			actURL := r.prefix + "/" + url.PathEscape(idStr) + "/" + act.Name
			actionStates = append(actionStates, ActionState{
				Name:    act.Name,
				Label:   act.Label,
				URL:     actURL,
				Tone:    act.Tone,
				Confirm: act.Confirm,
			})
			actionViews = append(actionViews, resourceActionView{
				Label:   act.Label,
				URL:     actURL,
				Tone:    act.Tone,
				Confirm: act.Confirm,
				Version: ver,
			})
		}

		if r.cfg.RenderDetail != nil {
			dctx := DetailContext[T]{
				Object:        &obj,
				ID:            idStr,
				CanEdit:       canEdit,
				CanDelete:     canDelete,
				EditURL:       editURL,
				DeleteURL:     deleteURL,
				ListURL:       r.listURL,
				Version:       ver,
				CSRFToken:     csrfTok,
				Messages:      messages,
				Items:         items,
				Actions:       actionStates,
				res:           r,
				relatedLabels: relLabels,
			}
			renderSafe(w, func(rw http.ResponseWriter) error {
				return r.cfg.RenderDetail(rw, req, dctx)
			})
			return
		}

		heading := r.itemHeading(req.Context(), &obj, relLabels)
		var extra ui.Content
		if r.cfg.DetailExtra != nil {
			extra = r.cfg.DetailExtra(req, &obj)
		}
		data := resourceDetailPageData{
			Title:     heading + " — " + r.title,
			Heading:   heading,
			Singular:  r.singular,
			Shell:     r.cfg.Shell,
			CSRFToken: csrfTok,
			Messages:  messages,
			Breadcrumbs: []kit.Breadcrumb{
				{Label: r.title, Href: r.listURL},
				{Label: heading},
			},
			Items:     items,
			EditURL:   editURL,
			DeleteURL: deleteURL,
			Actions:   actionViews,
			Extra:     extra,
		}
		if err := ui.NewResponse(http.StatusOK, ui.Fragment(resourceDetailPage(data))).WriteTo(w, req); err != nil && !ui.Committed(err) {
			response.Error(w, http.StatusInternalServerError)
		}
	}
}

func (r *Resource[T]) handleCreate() http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet && req.Method != http.MethodHead && req.Method != http.MethodPost {
			w.Header().Set("Allow", "GET, HEAD, POST")
			response.Error(w, http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		if !r.policy.Allows(req, ActionCreate, nil) {
			r.deny(w, req)
			return
		}

		var seed T
		if r.cfg.Seed != nil {
			seed = r.cfg.Seed(req)
		}

		createURL := r.prefix + "/new"
		if req.Method != http.MethodPost {
			vals := r.resourceObjectValues(req.Context(), &seed, true)
			fieldsWithChoices, err := r.populateFormFieldChoices(req, r.createFields, vals)
			if err != nil {
				response.Error(w, http.StatusInternalServerError)
				return
			}
			state := FormState[T]{
				Object:  &seed,
				Values:  vals,
				Version: r.baseForm.Version(req.Context(), &seed),
				fields:  BuildFieldProps(fieldsWithChoices, vals, nil),
			}
			r.renderForm(w, req, http.StatusOK, false, createURL, r.listURL, state)
			return
		}

		parsed, err := forms.Parse(req)
		if err != nil {
			response.Error(w, http.StatusBadRequest)
			return
		}

		reqCtx := context.WithValue(req.Context(), resourceRequestKey{}, req)
		created, err := r.baseForm.Bind(parsed.Values).CreateWithOptions(reqCtx, seed, model.SaveOptions[T]{
			BeforeSave: func(_ context.Context, _ *gorm.DB, proposed *T) error {
				if !r.policy.Allows(req, ActionCreate, proposed) {
					return errDenied
				}
				return nil
			},
		})
		if err != nil {
			if errors.Is(err, errDenied) {
				r.deny(w, req)
				return
			}
			var validation model.Errors
			if errors.As(err, &validation) {
				vals := cloneValues(parsed.Values)
				fieldsWithChoices, ferr := r.populateFormFieldChoices(req, r.createFields, vals)
				if ferr != nil {
					response.Error(w, http.StatusInternalServerError)
					return
				}
				state := FormState[T]{
					Object:  &seed,
					Values:  vals,
					Errors:  validation,
					Version: parsed.Values.Get("_version"),
					fields:  BuildFieldProps(fieldsWithChoices, vals, validation),
				}
				r.renderForm(w, req, http.StatusUnprocessableEntity, false, createURL, r.listURL, state)
				return
			}
			response.Error(w, http.StatusInternalServerError)
			return
		}

		target := r.detailURL(created)
		if !response.LocalPath(target) {
			response.Error(w, http.StatusInternalServerError)
			return
		}
		flashSuccess(req.Context(), r.cfg.FlashCreate)
		r.redirectSuccess(w, req, target)
	}
}

func (r *Resource[T]) handleUpdate() http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet && req.Method != http.MethodHead && req.Method != http.MethodPost {
			w.Header().Set("Allow", "GET, HEAD, POST")
			response.Error(w, http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		if !r.policy.Allows(req, ActionUpdate, nil) {
			r.deny(w, req)
			return
		}

		id, ok := r.parsePK(req.PathValue(r.param))
		if !ok {
			response.Error(w, http.StatusNotFound)
			return
		}

		if req.Method != http.MethodPost {
			q := r.scopedQuery(req, r.cfg.DB, true)
			if q == nil {
				response.Error(w, http.StatusInternalServerError)
				return
			}
			var obj T
			if err := q.Where(pkEq(r.pk, id)).First(&obj).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					response.Error(w, http.StatusNotFound)
				} else {
					response.Error(w, http.StatusInternalServerError)
				}
				return
			}
			if !r.policy.Allows(req, ActionUpdate, &obj) {
				r.deny(w, req)
				return
			}
			vals := r.resourceObjectValues(req.Context(), &obj, false)
			fieldsWithChoices, err := r.populateFormFieldChoices(req, r.updateFields, vals)
			if err != nil {
				response.Error(w, http.StatusInternalServerError)
				return
			}
			state := FormState[T]{
				Object:  &obj,
				Values:  vals,
				Version: r.baseForm.Version(req.Context(), &obj),
				fields:  BuildFieldProps(fieldsWithChoices, vals, nil),
			}
			r.renderForm(w, req, http.StatusOK, true, r.editURL(&obj), r.detailURL(&obj), state)
			return
		}

		parsed, err := forms.Parse(req)
		if err != nil {
			response.Error(w, http.StatusBadRequest)
			return
		}

		var obj T
		var updated *T
		reqCtx := context.WithValue(req.Context(), resourceRequestKey{}, req)
		saveErr := database.Atomic(req.Context(), r.cfg.DB, func(tx *gorm.DB) error {
			var locked T
			tq := r.scopedQuery(req, tx, false)
			if tq == nil {
				return fmt.Errorf("views.Resource update: scope returned nil")
			}
			if err := tq.Clauses(clause.Locking{Strength: "UPDATE"}).Where(pkEq(r.pk, id)).First(&locked).Error; err != nil {
				return err
			}
			obj = locked
			if !r.policy.Allows(req, ActionUpdate, &locked) {
				return errDenied
			}
			saved, err := r.baseForm.Bind(parsed.Values).UpdateWithOptions(reqCtx, id, nil, model.SaveOptions[T]{
				Tx:     tx,
				Locked: &locked,
				BeforeSave: func(_ context.Context, _ *gorm.DB, proposed *T) error {
					if !r.policy.Allows(req, ActionUpdate, proposed) {
						return errDenied
					}
					return nil
				},
			})
			if err != nil {
				return err
			}
			updated = saved
			return nil
		})

		if saveErr != nil {
			if errors.Is(saveErr, errDenied) {
				r.deny(w, req)
				return
			}
			if errors.Is(saveErr, gorm.ErrRecordNotFound) {
				response.Error(w, http.StatusNotFound)
				return
			}
			editActionURL := r.prefix + "/" + url.PathEscape(fmt.Sprint(id)) + "/edit"
			cancelURL := r.prefix + "/" + url.PathEscape(fmt.Sprint(id))
			if errors.Is(saveErr, model.ErrConflict) {
				vals := cloneValues(parsed.Values)
				r.mergeReadOnlyValues(req.Context(), &obj, vals)
				fieldsWithChoices, ferr := r.populateFormFieldChoices(req, r.updateFields, vals)
				if ferr != nil {
					response.Error(w, http.StatusInternalServerError)
					return
				}
				state := FormState[T]{
					Object:   &obj,
					Values:   vals,
					Conflict: true,
					Version:  parsed.Values.Get("_version"),
					fields:   BuildFieldProps(fieldsWithChoices, vals, nil),
				}
				r.renderForm(w, req, http.StatusConflict, true, editActionURL, cancelURL, state)
				return
			}
			var validation model.Errors
			if errors.As(saveErr, &validation) {
				vals := cloneValues(parsed.Values)
				r.mergeReadOnlyValues(req.Context(), &obj, vals)
				fieldsWithChoices, ferr := r.populateFormFieldChoices(req, r.updateFields, vals)
				if ferr != nil {
					response.Error(w, http.StatusInternalServerError)
					return
				}
				state := FormState[T]{
					Object:  &obj,
					Values:  vals,
					Errors:  validation,
					Version: parsed.Values.Get("_version"),
					fields:  BuildFieldProps(fieldsWithChoices, vals, validation),
				}
				r.renderForm(w, req, http.StatusUnprocessableEntity, true, editActionURL, cancelURL, state)
				return
			}
			response.Error(w, http.StatusInternalServerError)
			return
		}

		target := r.detailURL(updated)
		if !response.LocalPath(target) {
			response.Error(w, http.StatusInternalServerError)
			return
		}
		flashSuccess(req.Context(), r.cfg.FlashUpdate)
		r.redirectSuccess(w, req, target)
	}
}

func (r *Resource[T]) handleDeleteConfirm() http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet && req.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			response.Error(w, http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		if !r.policy.Allows(req, ActionDelete, nil) {
			r.deny(w, req)
			return
		}
		id, ok := r.parsePK(req.PathValue(r.param))
		if !ok {
			response.Error(w, http.StatusNotFound)
			return
		}
		q := r.scopedQuery(req, r.cfg.DB, true)
		if q == nil {
			response.Error(w, http.StatusInternalServerError)
			return
		}
		var obj T
		if err := q.Where(pkEq(r.pk, id)).First(&obj).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				response.Error(w, http.StatusNotFound)
			} else {
				response.Error(w, http.StatusInternalServerError)
			}
			return
		}
		if !r.policy.Allows(req, ActionDelete, &obj) {
			r.deny(w, req)
			return
		}

		relLabels, err := r.batchRelatedLabels(req, r.detailFields, []*T{&obj})
		if err != nil {
			response.Error(w, http.StatusInternalServerError)
			return
		}
		items := r.buildDetailItems(req.Context(), &obj, relLabels)
		idStr := r.pkString(req.Context(), &obj)
		ver := r.baseForm.Version(req.Context(), &obj)
		csrfTok := r.csrfToken(req.Context())
		messages, _ := flash.From(req.Context()).Pop(req.Context())
		detailURL := r.detailURL(&obj)
		deleteURL := r.deleteURL(&obj)

		if r.cfg.RenderDelete != nil {
			dctx := DetailContext[T]{
				Object:        &obj,
				ID:            idStr,
				CanDelete:     true,
				DeleteURL:     deleteURL,
				ListURL:       r.listURL,
				Version:       ver,
				CSRFToken:     csrfTok,
				Messages:      messages,
				Items:         items,
				res:           r,
				relatedLabels: relLabels,
			}
			renderSafe(w, func(rw http.ResponseWriter) error {
				return r.cfg.RenderDelete(rw, req, dctx)
			})
			return
		}

		heading := r.itemHeading(req.Context(), &obj, relLabels)
		data := resourceDeletePageData{
			Title:     "Delete " + heading + " — " + r.title,
			Heading:   "Delete " + r.singular,
			CardTitle: heading,
			Singular:  r.singular,
			Shell:     r.cfg.Shell,
			CSRFToken: csrfTok,
			Messages:  messages,
			Breadcrumbs: []kit.Breadcrumb{
				{Label: r.title, Href: r.listURL},
				{Label: heading, Href: detailURL},
				{Label: "Delete"},
			},
			Message:   "This action cannot be undone. Are you sure you want to permanently delete this " + strings.ToLower(r.singular) + "?",
			Items:     items,
			DeleteURL: deleteURL,
			CancelURL: detailURL,
			Version:   ver,
		}
		if err := ui.NewResponse(http.StatusOK, ui.Fragment(resourceDeletePage(data))).WriteTo(w, req); err != nil && !ui.Committed(err) {
			response.Error(w, http.StatusInternalServerError)
		}
	}
}

func (r *Resource[T]) handleDelete() http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			response.Error(w, http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		if !r.policy.Allows(req, ActionDelete, nil) {
			r.deny(w, req)
			return
		}
		id, ok := r.parsePK(req.PathValue(r.param))
		if !ok {
			response.Error(w, http.StatusNotFound)
			return
		}
		parsed, err := forms.Parse(req)
		if err != nil {
			response.Error(w, http.StatusBadRequest)
			return
		}

		delErr := database.Atomic(req.Context(), r.cfg.DB, func(tx *gorm.DB) error {
			var locked T
			tq := r.scopedQuery(req, tx, false)
			if tq == nil {
				return fmt.Errorf("views.Resource delete: scope returned nil")
			}
			if err := tq.Clauses(clause.Locking{Strength: "UPDATE"}).Where(pkEq(r.pk, id)).First(&locked).Error; err != nil {
				return err
			}
			if !r.policy.Allows(req, ActionDelete, &locked) {
				return errDenied
			}
			if r.versionField != nil {
				if err := checkVersionField(req.Context(), r.versionField, &locked, parsed.Values); err != nil {
					return err
				}
			}
			if r.cfg.BeforeDelete != nil {
				if err := r.cfg.BeforeDelete(req.Context(), tx, &locked); err != nil {
					return err
				}
			}
			res := tx.Where(pkEq(r.pk, id)).Delete(new(T))
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected != 1 {
				return gorm.ErrRecordNotFound
			}
			return nil
		})

		if delErr != nil {
			var validation model.Errors
			switch {
			case errors.Is(delErr, errDenied):
				r.deny(w, req)
			case errors.Is(delErr, gorm.ErrRecordNotFound):
				response.Error(w, http.StatusNotFound)
			case errors.Is(delErr, model.ErrConflict):
				response.Error(w, http.StatusConflict)
			case errors.As(delErr, &validation):
				response.Error(w, http.StatusUnprocessableEntity)
			default:
				response.Error(w, http.StatusInternalServerError)
			}
			return
		}

		flashSuccess(req.Context(), r.cfg.FlashDelete)
		r.redirectSuccess(w, req, r.listURL)
	}
}

func (r *Resource[T]) handleMemberAction(act Action[T]) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			response.Error(w, http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		if act.Authorize == nil {
			op := act.Permission
			if op == "" {
				op = ActionUpdate
			}
			if !r.policy.Allows(req, op, nil) {
				r.deny(w, req)
				return
			}
		}

		id, ok := r.parsePK(req.PathValue(r.param))
		if !ok {
			response.Error(w, http.StatusNotFound)
			return
		}
		parsed, err := forms.Parse(req)
		if err != nil {
			response.Error(w, http.StatusBadRequest)
			return
		}

		var acted T
		actErr := database.Atomic(req.Context(), r.cfg.DB, func(tx *gorm.DB) error {
			var locked T
			tq := r.scopedQuery(req, tx, false)
			if tq == nil {
				return fmt.Errorf("views.Resource action: scope returned nil")
			}
			if err := tq.Clauses(clause.Locking{Strength: "UPDATE"}).Where(pkEq(r.pk, id)).First(&locked).Error; err != nil {
				return err
			}
			if !r.actionAllowed(req, act, &locked) {
				return errDenied
			}
			if r.versionField != nil && parsed.Values.Has("_version") {
				if err := checkVersionField(req.Context(), r.versionField, &locked, parsed.Values); err != nil {
					return err
				}
			}
			if err := act.Run(req.Context(), tx, &locked); err != nil {
				return err
			}
			acted = locked
			return nil
		})

		if actErr != nil {
			var validation model.Errors
			switch {
			case errors.Is(actErr, errDenied):
				r.deny(w, req)
			case errors.Is(actErr, gorm.ErrRecordNotFound):
				response.Error(w, http.StatusNotFound)
			case errors.Is(actErr, model.ErrConflict):
				response.Error(w, http.StatusConflict)
			case errors.As(actErr, &validation):
				response.Error(w, http.StatusUnprocessableEntity)
			default:
				response.Error(w, http.StatusInternalServerError)
			}
			return
		}

		target := r.detailURL(&acted)
		if act.SuccessURL != nil {
			target = act.SuccessURL(req, &acted)
		}
		if !response.LocalPath(target) {
			response.Error(w, http.StatusInternalServerError)
			return
		}
		flashSuccess(req.Context(), act.Flash)
		r.redirectSuccess(w, req, target)
	}
}

func (r *Resource[T]) handleCollectionAction(act Action[T]) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			response.Error(w, http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		if !r.actionAllowed(req, act, nil) {
			r.deny(w, req)
			return
		}
		if _, err := forms.Parse(req); err != nil {
			response.Error(w, http.StatusBadRequest)
			return
		}

		actErr := database.Atomic(req.Context(), r.cfg.DB, func(tx *gorm.DB) error {
			return act.Run(req.Context(), tx, nil)
		})
		if actErr != nil {
			var validation model.Errors
			switch {
			case errors.Is(actErr, errDenied):
				r.deny(w, req)
			case errors.Is(actErr, model.ErrConflict):
				response.Error(w, http.StatusConflict)
			case errors.As(actErr, &validation):
				response.Error(w, http.StatusUnprocessableEntity)
			default:
				response.Error(w, http.StatusInternalServerError)
			}
			return
		}

		target := r.listURL
		if act.SuccessURL != nil {
			target = act.SuccessURL(req, nil)
		}
		if !response.LocalPath(target) {
			response.Error(w, http.StatusInternalServerError)
			return
		}
		flashSuccess(req.Context(), act.Flash)
		r.redirectSuccess(w, req, target)
	}
}

func (r *Resource[T]) renderForm(w http.ResponseWriter, req *http.Request, status int, isEdit bool, actionURL, cancelURL string, state FormState[T]) {
	csrfTok := r.csrfToken(req.Context())
	var messages []flash.Message
	if status == http.StatusOK {
		messages, _ = flash.From(req.Context()).Pop(req.Context())
	}

	if r.cfg.RenderForm != nil {
		fctx := FormContext[T]{
			State:     state,
			IsEdit:    isEdit,
			ActionURL: actionURL,
			CancelURL: cancelURL,
			ListURL:   r.listURL,
			CSRFToken: csrfTok,
			Messages:  messages,
		}
		renderSafe(w, func(rw http.ResponseWriter) error {
			return r.cfg.RenderForm(rw, req, status, fctx)
		})
		return
	}

	heading := "New " + r.singular
	submitLabel := "Create " + r.singular
	breadcrumbs := []kit.Breadcrumb{
		{Label: r.title, Href: r.listURL},
		{Label: "New"},
	}
	if isEdit {
		heading = "Edit " + r.singular
		submitLabel = "Save changes"
		itemLabel := r.singular
		if state.Object != nil {
			itemLabel = r.itemHeading(req.Context(), state.Object, nil)
		}
		breadcrumbs = []kit.Breadcrumb{
			{Label: r.title, Href: r.listURL},
			{Label: itemLabel, Href: cancelURL},
			{Label: "Edit"},
		}
	}

	formErr := state.Errors[""]
	if formErr == "" && state.Errors["_version"] != "" {
		formErr = state.Errors["_version"]
	}
	if formErr == "" && len(state.Errors) > 0 {
		formErr = "Please correct the highlighted fields."
	}

	data := resourceFormPageData{
		Title:       heading + " — " + r.title,
		Heading:     heading,
		CardTitle:   heading,
		Shell:       r.cfg.Shell,
		CSRFToken:   csrfTok,
		Messages:    messages,
		Breadcrumbs: breadcrumbs,
		Form: kit.ModelFormProps{
			Action:      actionURL,
			Method:      "post",
			CSRFToken:   csrfTok,
			Version:     state.Version,
			Conflict:    state.Conflict,
			Error:       formErr,
			Fields:      state.Fields(),
			SubmitLabel: submitLabel,
			CancelHref:  cancelURL,
		},
	}
	if err := ui.NewResponse(status, ui.Fragment(resourceFormPage(data))).WriteTo(w, req); err != nil && !ui.Committed(err) {
		response.Error(w, http.StatusInternalServerError)
	}
}

func (r *Resource[T]) hasSearchEnabled() bool {
	return r.cfg.SearchHook != nil || r.hasPGSearch || len(r.searchFields) > 0
}

func (r *Resource[T]) applySearch(req *http.Request, q *gorm.DB, raw string) (*gorm.DB, string, error) {
	search := strings.TrimSpace(raw)
	if search == "" || !r.hasSearchEnabled() {
		return q, search, nil
	}
	if !utf8.ValidString(search) || utf8.RuneCountInString(search) > maxSearchRunes {
		return nil, "", fmt.Errorf("%w: search must be valid UTF-8 of at most %d runes", errBadRequest, maxSearchRunes)
	}
	if r.cfg.SearchHook != nil {
		next := r.cfg.SearchHook(req, q, search)
		if next == nil {
			return nil, "", errors.New("views.Resource: SearchHook returned nil")
		}
		return next, search, nil
	}
	if r.hasPGSearch {
		scopeFn, err := pgsearch.Match(r.cfg.Search, search, r.cfg.SearchOptions)
		if err == nil {
			return scopeFn(q), search, nil
		}
		if !errors.Is(err, pgsearch.ErrEmptyQuery) {
			return nil, "", err
		}
		if len(r.searchFields) == 0 {
			return q.Where("1 = 0"), search, nil
		}
	}
	terms := strings.Fields(search)
	if len(terms) > maxSearchTerms {
		return nil, "", fmt.Errorf("%w: search has more than %d terms", errBadRequest, maxSearchTerms)
	}
	for _, term := range terms {
		pattern := "%" + escapeLikePattern.Replace(term) + "%"
		predicate := `? ILIKE ? ESCAPE '\'`
		if q.Dialector.Name() == "sqlite" {
			predicate = `lower(?) LIKE lower(?) ESCAPE '\'`
		}
		matches := make([]clause.Expression, 0, len(r.searchFields))
		for _, sf := range r.searchFields {
			matches = append(matches, clause.Expr{
				SQL:  predicate,
				Vars: []any{currentColumn(sf.schema), pattern},
			})
		}
		q = q.Where(clause.Or(matches...))
	}
	return q, search, nil
}

func (r *Resource[T]) batchRelatedLabels(req *http.Request, fields []resolvedField, objs []*T) (map[string]map[string]string, error) {
	if len(objs) == 0 {
		return nil, nil
	}
	var out map[string]map[string]string
	for _, rf := range fields {
		if rf.spec.Related == nil {
			continue
		}
		keys := make([]string, 0, len(objs))
		for _, obj := range objs {
			v, _ := rf.schema.ValueOf(req.Context(), reflect.ValueOf(obj))
			if k := formatValue(v); k != "" && k != "0" {
				keys = append(keys, k)
			}
		}
		if len(keys) == 0 {
			continue
		}
		labels, err := rf.spec.Related.backend.labels(req, r.cfg.DB, keys)
		if err != nil {
			return nil, err
		}
		if out == nil {
			out = map[string]map[string]string{}
		}
		out[rf.spec.Name] = labels
	}
	return out, nil
}

func (r *Resource[T]) formatResolvedField(ctx context.Context, rf resolvedField, obj *T, relLabels map[string]map[string]string) string {
	val, _ := rf.schema.ValueOf(ctx, reflect.ValueOf(obj))
	if rf.spec.Format != nil {
		return rf.spec.Format(val)
	}
	if rf.spec.Related != nil {
		if k := formatValue(val); k != "" && k != "0" {
			if labels := relLabels[rf.spec.Name]; labels != nil {
				if lbl, ok := labels[k]; ok {
					return lbl
				}
			}
		} else {
			return ""
		}
	}
	if len(rf.spec.Choices) > 0 {
		if lbl, ok := choiceLabel(rf.spec.Choices, formatValue(val)); ok {
			return lbl
		}
	}
	return displayFieldValue(val)
}

func (r *Resource[T]) renderCell(ctx context.Context, rf resolvedField, obj *T, relLabels map[string]map[string]string) resourceCell {
	val, _ := rf.schema.ValueOf(ctx, reflect.ValueOf(obj))
	text := r.formatResolvedField(ctx, rf, obj, relLabels)
	cell := resourceCell{Text: text}
	if rf.spec.Badge != nil {
		if tone := rf.spec.Badge(val); tone != "" {
			cell.Tone = tone
			cell.HasTone = true
		}
	}
	return cell
}

func (r *Resource[T]) buildDetailItems(ctx context.Context, obj *T, relLabels map[string]map[string]string) []kit.DetailItem {
	items := make([]kit.DetailItem, 0, len(r.detailFields))
	for _, df := range r.detailFields {
		cell := r.renderCell(ctx, df, obj, relLabels)
		item := kit.DetailItem{Label: df.label, Value: cell.Text}
		if cell.HasTone {
			item.Content = kit.Badge.Call(kit.BadgeProps{Label: cell.Text, Tone: cell.Tone}, ui.NoSlots{})
		}
		items = append(items, item)
	}
	return items
}

func (r *Resource[T]) displayFieldByName(ctx context.Context, fieldName string, obj *T, relLabels map[string]map[string]string) string {
	rf, ok := r.fieldsByName[fieldName]
	if !ok || obj == nil {
		return ""
	}
	return r.formatResolvedField(ctx, rf, obj, relLabels)
}

func (r *Resource[T]) resourceObjectValues(ctx context.Context, obj *T, skipZero bool) url.Values {
	out := url.Values{}
	rv := reflect.ValueOf(obj)
	for _, rf := range r.fields {
		val, zero := rf.schema.ValueOf(ctx, rv)
		if skipZero && zero {
			continue
		}
		if rf.spec.Related != nil && formatValue(val) == "0" {
			continue
		}
		out.Set(rf.input, formatInputValue(val, rf.widget))
	}
	return out
}

func (r *Resource[T]) mergeReadOnlyValues(ctx context.Context, obj *T, vals url.Values) {
	if obj == nil || vals == nil {
		return
	}
	rv := reflect.ValueOf(obj)
	for _, rf := range r.fields {
		if !rf.spec.ReadOnly {
			continue
		}
		val, _ := rf.schema.ValueOf(ctx, rv)
		vals.Set(rf.input, formatInputValue(val, rf.widget))
	}
}

func (r *Resource[T]) populateFormFieldChoices(req *http.Request, fields []Field, vals url.Values) ([]Field, error) {
	out := make([]Field, len(fields))
	for i, f := range fields {
		out[i] = f
		if f.Related != nil {
			choices, hasMore, err := f.Related.backend.choices(req, r.cfg.DB)
			if err != nil {
				return nil, err
			}
			cur := ""
			if vals != nil {
				cur = vals.Get(f.Input)
			}
			if cur != "" && !slices.ContainsFunc(choices, func(c forms.Choice) bool { return c.Value == cur }) && hasMore {
				lbl, ok, lerr := f.Related.backend.label(req, r.cfg.DB, cur)
				if lerr != nil {
					return nil, lerr
				}
				if ok {
					choices = append([]forms.Choice{{Value: cur, Label: lbl}}, choices...)
				}
			}
			out[i].Choices = withBlankChoiceIfNeeded(choices, f.Required && !f.ReadOnly, cur)
		} else if len(f.Choices) > 0 && (f.Widget == "select" || f.Widget == "") {
			cur := ""
			if vals != nil {
				cur = vals.Get(f.Input)
			}
			out[i].Choices = withBlankChoiceIfNeeded(f.Choices, f.Required && !f.ReadOnly, cur)
		}
	}
	return out, nil
}

func singleQueryParam(query url.Values, name string) (string, error) {
	values := query[name]
	if len(values) > 1 {
		return "", fmt.Errorf("%w: %s must appear once", errBadRequest, name)
	}
	if len(values) == 0 {
		return "", nil
	}
	return values[0], nil
}

func parseFilterValue(f *schema.Field, value string) (any, error) {
	switch fieldDataType(f) {
	case schema.Bool:
		return strconv.ParseBool(value)
	case schema.Int:
		return strconv.ParseInt(value, 10, 64)
	case schema.Uint:
		return strconv.ParseUint(value, 10, 64)
	case schema.Float:
		return strconv.ParseFloat(value, 64)
	default:
		return value, nil
	}
}

func sortQueryURL(query url.Values, inputName, fieldName, current string) (string, string) {
	next, state := inputName, ""
	switch current {
	case inputName, fieldName:
		next, state = "-"+inputName, "ascending"
	case "-" + inputName, "-" + fieldName:
		state = "descending"
	}
	values := url.Values{}
	for k, v := range query {
		values[k] = append([]string(nil), v...)
	}
	values.Del("page")
	values.Set("o", next)
	return "?" + values.Encode(), state
}

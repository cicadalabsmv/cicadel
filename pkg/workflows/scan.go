package workflows

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Catalog holds all workflows, workflow parts, internal opt-outs, unannotated
// routes/resources, E2E traceability links, and pre-E2E RBAC/parity anomalies
// discovered by scanning a project directory.
type Catalog struct {
	Dir         string              `json:"dir"`
	Workflows   []Spec              `json:"workflows"`
	Parts       []Spec              `json:"parts,omitempty"`
	Internal    []Spec              `json:"internal,omitempty"`
	Unannotated []UnannotatedTarget `json:"unannotated,omitempty"`
	E2ELinks    []E2ELink           `json:"e2e_links,omitempty"`
	Anomalies   []Anomaly           `json:"anomalies,omitempty"`
	Roles       []string            `json:"roles,omitempty"`
	Modules     []string            `json:"modules,omitempty"`
}

// UnannotatedTarget records a discovered route or resource that lacks both a
// workflow specification and an explicit internal opt-out.
type UnannotatedTarget struct {
	Kind             string `json:"kind"` // "route", "resource"
	Module           string `json:"module,omitempty"`
	Method           string `json:"method,omitempty"`
	Path             string `json:"path,omitempty"`
	RouteName        string `json:"route_name,omitempty"`
	Symbol           string `json:"symbol,omitempty"`
	File             string `json:"file"`
	Line             int    `json:"line"`
	HandlerFile      string `json:"handler_file,omitempty"`
	HandlerLine      int    `json:"handler_line,omitempty"`
	LoginNotRequired bool   `json:"login_not_required,omitempty"`
}

// Anomaly records a pre-E2E RBAC, security, or parity finding discovered during
// static analysis.
type Anomaly struct {
	Code       string `json:"code"`
	File       string `json:"file"`
	Line       int    `json:"line"`
	WorkflowID string `json:"workflow_id,omitempty"`
	Symbol     string `json:"symbol,omitempty"`
	Method     string `json:"method,omitempty"`
	Path       string `json:"path,omitempty"`
	Message    string `json:"message"`
	FixHint    string `json:"fix_hint,omitempty"`
}

type scannedFile struct {
	relPath        string
	pkgName        string
	astFile        *ast.File
	urlsAlias      string
	viewsAlias     string
	workflowsAlias string
	importsByAlias map[string]string
}

type crossOriginRedirectHit struct {
	line   int
	target string
}

type funcInfo struct {
	name                 string
	recvType             string
	file                 string
	line                 int
	doc                  *ast.CommentGroup
	body                 *ast.BlockStmt
	isHTTPHandler        bool
	returnsHandler       bool
	hasNoStore           bool
	isJSONOnly           bool
	hasFormActionHelper  bool
	crossOriginRedirects []crossOriginRedirectHit
	calledHelpers        []string
	parsedSpec           Spec
	hasDocSpec           bool
	mountedByRoute       bool
	consumedByRes        bool
}

type scannedPackage struct {
	dir           string
	relDir        string
	pkgName       string
	moduleName    string
	files         []*scannedFile
	testFiles     []*scannedFile
	consts        map[string]string
	specVars      map[string]Spec
	resConfigVars map[string]*ast.CompositeLit
	funcs         map[string]*funcInfo
	orderedFuncs  []*funcInfo
}

type routeContext struct {
	prefix           string
	namespace        string
	loginNotRequired bool
	attachedSpec     *Spec
	stmtDoc          *ast.CommentGroup
}

type discoveredRoute struct {
	method                     string
	path                       string
	routeName                  string
	symbol                     string
	file                       string
	line                       int
	module                     string
	loginNotRequired           bool
	hasFormActionWrapper       bool
	spec                       *Spec
	handlerFunc                *funcInfo
	handlerPkg                 *scannedPackage
	inlineBody                 *ast.BlockStmt
	inlineHasNoStore           bool
	inlineIsJSONOnly           bool
	inlineHasFormAction        bool
	inlineCrossOriginRedirects []crossOriginRedirectHit
}

type scannedPart struct {
	spec        Spec
	sp          *scannedPackage
	dr          *discoveredRoute
	fn          *funcInfo
	handlerFile string
	handlerLine int
}

// ScanDir walks dir and extracts workflow specs, routes, views.Resource
// definitions, pre-E2E RBAC/parity anomalies, and *_test.go E2E traceability
// links into a deterministic Catalog.
func ScanDir(dir string) (*Catalog, error) {
	if dir == "" {
		dir = "."
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("workflows.ScanDir: %w", err)
	}
	info, err := os.Stat(absDir)
	if err != nil {
		return nil, fmt.Errorf("workflows.ScanDir: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("workflows.ScanDir: %q is not a directory", dir)
	}

	fset := token.NewFileSet()
	pkgByDir := map[string]*scannedPackage{}
	var pkgDirs []string

	err = filepath.WalkDir(absDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if path == absDir {
				return nil
			}
			switch d.Name() {
			case ".git", "vendor", "node_modules", "testdata", "agentdocs":
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if !strings.HasSuffix(name, ".go") {
			return nil
		}
		if strings.HasSuffix(name, "_templ.go") || strings.HasSuffix(name, "_tsx_templ.go") {
			return nil
		}

		astFile, parseErr := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if parseErr != nil {
			return fmt.Errorf("parse %s: %w", path, parseErr)
		}

		relPath, err := filepath.Rel(absDir, path)
		if err != nil {
			relPath = path
		}
		relPath = filepath.ToSlash(relPath)

		pkgDir := filepath.Dir(path)
		relDir, err := filepath.Rel(absDir, pkgDir)
		if err != nil {
			relDir = "."
		}
		relDir = filepath.ToSlash(relDir)

		sp, ok := pkgByDir[pkgDir]
		if !ok {
			sp = &scannedPackage{
				dir:           pkgDir,
				relDir:        relDir,
				consts:        map[string]string{},
				specVars:      map[string]Spec{},
				resConfigVars: map[string]*ast.CompositeLit{},
				funcs:         map[string]*funcInfo{},
			}
			pkgByDir[pkgDir] = sp
			pkgDirs = append(pkgDirs, pkgDir)
		}

		sf := &scannedFile{
			relPath:        relPath,
			pkgName:        astFile.Name.Name,
			astFile:        astFile,
			importsByAlias: map[string]string{},
		}
		analyzeImports(sf)

		if strings.HasSuffix(name, "_test.go") {
			sp.testFiles = append(sp.testFiles, sf)
		} else {
			if sp.pkgName == "" {
				sp.pkgName = astFile.Name.Name
			}
			sp.files = append(sp.files, sf)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("workflows.ScanDir: %w", err)
	}

	sort.Strings(pkgDirs)

	// Pass 1: index symbols, constants, spec vars, and handler bodies in every package.
	pkgsByName := map[string][]*scannedPackage{}
	for _, pkgDir := range pkgDirs {
		sp := pkgByDir[pkgDir]
		sort.Slice(sp.files, func(i, j int) bool { return sp.files[i].relPath < sp.files[j].relPath })
		sort.Slice(sp.testFiles, func(i, j int) bool { return sp.testFiles[i].relPath < sp.testFiles[j].relPath })
		sp.moduleName = deriveModuleName(sp.pkgName, sp.relDir)
		indexPackage(fset, sp)
		if sp.pkgName != "" {
			pkgsByName[sp.pkgName] = append(pkgsByName[sp.pkgName], sp)
		}
	}

	cat := &Catalog{
		Dir:       absDir,
		Workflows: []Spec{},
	}
	var scannedParts []scannedPart

	// Pass 2: discover routes, views.Resource definitions, standalone handlers, and E2E links.
	for _, pkgDir := range pkgDirs {
		sp := pkgByDir[pkgDir]
		scanPackageRoutesAndResources(fset, sp, pkgsByName, cat, &scannedParts)
	}

	// Pass 3: add standalone annotated handlers not already consumed by routes/resources.
	for _, pkgDir := range pkgDirs {
		sp := pkgByDir[pkgDir]
		for _, fn := range sp.orderedFuncs {
			if !fn.hasDocSpec || fn.mountedByRoute || fn.consumedByRes {
				continue
			}
			spec := fn.parsedSpec.Clone()
			if spec.Module == "" {
				spec.Module = sp.moduleName
			}
			if spec.Symbol == "" {
				spec.Symbol = fn.symbolName()
			}
			if spec.File == "" {
				spec.File = fn.file
			}
			if spec.Line == 0 {
				spec.Line = fn.line
			}
			if spec.Internal {
				cat.Internal = append(cat.Internal, spec)
				continue
			}
			if spec.PartOf != "" {
				cat.Parts = append(cat.Parts, spec)
				scannedParts = append(scannedParts, scannedPart{
					spec:        spec,
					sp:          sp,
					fn:          fn,
					handlerFile: fn.file,
					handlerLine: fn.line,
				})
				continue
			}
			if spec.Title == "" {
				spec.Title = DeriveTitle(spec.Symbol, spec.RouteName, spec.Path)
			}
			if spec.AuthSummary == "" {
				if slices.Contains(spec.Roles, "public") {
					spec.AuthSummary = "public"
				} else {
					spec.AuthSummary = "authenticated"
				}
			}
			cat.Workflows = append(cat.Workflows, spec)
			// Check missing_no_store for standalone authenticated HTML handlers.
			if fn.isHTTPHandler && !slices.Contains(spec.Roles, "public") && !strings.HasPrefix(spec.Path, "/api/") && !fn.isJSONOnly && !packageFuncHasNoStore(sp, fn) {
				cat.Anomalies = append(cat.Anomalies, Anomaly{
					Code:       CodeMissingNoStore,
					File:       fn.file,
					Line:       fn.line,
					WorkflowID: spec.ID,
					Symbol:     spec.Symbol,
					Method:     spec.Method,
					Path:       spec.Path,
					Message:    fmt.Sprintf("authenticated HTML handler %s does not set Cache-Control: no-store", spec.Symbol),
					FixHint:    `Set w.Header().Set("Cache-Control", "no-store") in authenticated HTML handlers (or use views.NewResource).`,
				})
			}
			// Check cross-origin POST form redirect CSP helper for standalone POST handlers.
			if fn.isHTTPHandler && strings.EqualFold(spec.Method, "POST") && len(fn.crossOriginRedirects) > 0 && !packageFuncHasFormActionHelper(sp, fn) {
				for _, hit := range fn.crossOriginRedirects {
					cat.Anomalies = append(cat.Anomalies, makeCrossOriginFormRedirectAnomaly(
						fn.file, hit.line, spec.ID, spec.Symbol, spec.Method, spec.Path, hit.target,
					))
				}
			}
		}
	}

	// Pass 4: scan *_test.go files for E2E traceability links and browser mutation interactions.
	for _, pkgDir := range pkgDirs {
		sp := pkgByDir[pkgDir]
		links := scanPackageTestFilesE2E(fset, sp)
		cat.E2ELinks = append(cat.E2ELinks, links...)
	}

	finalizeCatalog(cat, scannedParts)
	return cat, nil
}

func analyzeImports(sf *scannedFile) {
	sf.urlsAlias = "urls"
	sf.viewsAlias = "views"
	sf.workflowsAlias = "workflows"
	for _, imp := range sf.astFile.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		var alias string
		if imp.Name != nil && imp.Name.Name != "_" && imp.Name.Name != "." {
			alias = imp.Name.Name
		} else {
			alias = filepath.Base(path)
		}
		sf.importsByAlias[alias] = path
		switch {
		case path == "github.com/cicadalabsmv/cicadel/pkg/urls" || strings.HasSuffix(path, "/pkg/urls"):
			sf.urlsAlias = alias
		case path == "github.com/cicadalabsmv/cicadel/pkg/views" || strings.HasSuffix(path, "/pkg/views"):
			sf.viewsAlias = alias
		case path == "github.com/cicadalabsmv/cicadel/pkg/workflows" || strings.HasSuffix(path, "/pkg/workflows"):
			sf.workflowsAlias = alias
		}
	}
}

func deriveModuleName(pkgName, relDir string) string {
	if pkgName != "" && pkgName != "main" {
		return pkgName
	}
	if relDir != "" && relDir != "." {
		return filepath.Base(relDir)
	}
	if pkgName != "" {
		return pkgName
	}
	return "app"
}

func indexPackage(fset *token.FileSet, sp *scannedPackage) {
	// First collect string constants/vars so spec literals can reference them.
	for _, sf := range sp.files {
		for _, decl := range sf.astFile.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || (gd.Tok != token.CONST && gd.Tok != token.VAR) {
				continue
			}
			for _, spec := range gd.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, name := range vs.Names {
					if i >= len(vs.Values) {
						continue
					}
					if s, ok := evalStringExpr(vs.Values[i], sp.consts); ok {
						sp.consts[name.Name] = s
					}
				}
			}
		}
	}

	// Next collect package-level workflows.Spec and views.ResourceConfig vars, and functions.
	for _, sf := range sp.files {
		for _, decl := range sf.astFile.Decls {
			switch d := decl.(type) {
			case *ast.GenDecl:
				if d.Tok != token.VAR {
					continue
				}
				for _, spec := range d.Specs {
					vs, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for i, name := range vs.Names {
						if i >= len(vs.Values) {
							continue
						}
						val := vs.Values[i]
						if call, ok := val.(*ast.CallExpr); ok {
							if ws, ok := extractPartSpecFromCall(call, sf.workflowsAlias, sp.consts); ok {
								sp.specVars[name.Name] = ws
								continue
							}
						}
						if lit, ok := unwrapCompositeLit(val); ok {
							if isWorkflowSpecType(lit.Type, sf.workflowsAlias) {
								if ws, ok := extractSpecFromCompositeLit(lit, sp.consts); ok {
									sp.specVars[name.Name] = ws
								}
							} else if isResourceConfigType(lit.Type, sf.viewsAlias) {
								sp.resConfigVars[name.Name] = lit
							}
						}
					}
				}
			case *ast.FuncDecl:
				fn := &funcInfo{
					name:           d.Name.Name,
					recvType:       receiverTypeName(d.Recv),
					file:           sf.relPath,
					line:           fset.Position(d.Pos()).Line,
					doc:            d.Doc,
					body:           d.Body,
					isHTTPHandler:  isHTTPHandlerFuncType(d.Type),
					returnsHandler: returnsHTTPHandler(d.Type),
				}
				if d.Body != nil {
					fn.hasNoStore = blockSetsNoStore(d.Body, sp.consts)
					fn.isJSONOnly = blockIsJSONOnly(d.Body)
					fn.hasFormActionHelper = blockHasFormActionHelper(d.Body, sp.consts)
					fn.crossOriginRedirects = findCrossOriginRedirects(fset, d.Body, sp.consts)
					fn.calledHelpers = collectLocalCalls(d.Body)
				}
				if parsed, ok := ParseCommentGroup(d.Doc); ok {
					fn.parsedSpec = parsed
					fn.hasDocSpec = true
				}
				key := fn.symbolName()
				sp.funcs[key] = fn
				if fn.recvType != "" {
					if _, exists := sp.funcs[fn.name]; !exists {
						sp.funcs[fn.name] = fn
					}
				}
				sp.orderedFuncs = append(sp.orderedFuncs, fn)
			}
		}
	}
}

func (f *funcInfo) symbolName() string {
	if f.recvType != "" {
		return f.recvType + "." + f.name
	}
	return f.name
}

func receiverTypeName(recv *ast.FieldList) string {
	if recv == nil || len(recv.List) == 0 {
		return ""
	}
	t := recv.List[0].Type
	if star, ok := t.(*ast.StarExpr); ok {
		t = star.X
	}
	if idx, ok := t.(*ast.IndexExpr); ok {
		t = idx.X
	}
	if idxList, ok := t.(*ast.IndexListExpr); ok {
		t = idxList.X
	}
	if id, ok := t.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

func isHTTPHandlerFuncType(ft *ast.FuncType) bool {
	if ft == nil || ft.Params == nil {
		return false
	}
	var paramTypes []ast.Expr
	for _, field := range ft.Params.List {
		count := len(field.Names)
		if count == 0 {
			count = 1
		}
		for range count {
			paramTypes = append(paramTypes, field.Type)
		}
	}
	if len(paramTypes) != 2 {
		return false
	}
	return isSelectorNamed(paramTypes[0], "http", "ResponseWriter") &&
		isStarSelectorNamed(paramTypes[1], "http", "Request")
}

func returnsHTTPHandler(ft *ast.FuncType) bool {
	if ft == nil || ft.Results == nil {
		return false
	}
	for _, field := range ft.Results.List {
		if isSelectorNamed(field.Type, "http", "Handler") || isSelectorNamed(field.Type, "http", "HandlerFunc") {
			return true
		}
		if fnType, ok := field.Type.(*ast.FuncType); ok && isHTTPHandlerFuncType(fnType) {
			return true
		}
	}
	return false
}

func isSelectorNamed(expr ast.Expr, pkg, sel string) bool {
	s, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	id, ok := s.X.(*ast.Ident)
	return ok && id.Name == pkg && s.Sel.Name == sel
}

func isStarSelectorNamed(expr ast.Expr, pkg, sel string) bool {
	star, ok := expr.(*ast.StarExpr)
	if !ok {
		return false
	}
	return isSelectorNamed(star.X, pkg, sel)
}

func unwrapCompositeLit(expr ast.Expr) (*ast.CompositeLit, bool) {
	if expr == nil {
		return nil, false
	}
	switch e := expr.(type) {
	case *ast.ParenExpr:
		return unwrapCompositeLit(e.X)
	case *ast.UnaryExpr:
		if e.Op == token.AND {
			return unwrapCompositeLit(e.X)
		}
	case *ast.CompositeLit:
		return e, true
	}
	return nil, false
}

func isResourceConfigType(expr ast.Expr, viewsAlias string) bool {
	if expr == nil {
		return false
	}
	switch t := expr.(type) {
	case *ast.StarExpr:
		return isResourceConfigType(t.X, viewsAlias)
	case *ast.IndexExpr:
		return isResourceConfigType(t.X, viewsAlias)
	case *ast.IndexListExpr:
		return isResourceConfigType(t.X, viewsAlias)
	case *ast.SelectorExpr:
		if id, ok := t.X.(*ast.Ident); ok && t.Sel.Name == "ResourceConfig" {
			return id.Name == "views" || (viewsAlias != "" && id.Name == viewsAlias)
		}
	case *ast.Ident:
		return t.Name == "ResourceConfig"
	}
	return false
}

func blockSetsNoStore(body *ast.BlockStmt, consts map[string]string) bool {
	if body == nil {
		return false
	}
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}
		switch x := n.(type) {
		case *ast.BasicLit:
			if x.Kind == token.STRING {
				if s, err := strconv.Unquote(x.Value); err == nil {
					if strings.Contains(strings.ToLower(s), "no-store") {
						found = true
						return false
					}
				}
			}
		case *ast.Ident:
			if v, ok := consts[x.Name]; ok && strings.Contains(strings.ToLower(v), "no-store") {
				found = true
				return false
			}
		case *ast.CallExpr:
			if isViewsBuiltInHandlerCall(x) {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

func isViewsBuiltInHandlerCall(call *ast.CallExpr) bool {
	sel := callSelector(call.Fun)
	if sel == nil {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok || id.Name != "views" {
		return false
	}
	switch sel.Sel.Name {
	case "NewResource", "List", "Detail", "Create", "Update", "Delete", "Form":
		return true
	}
	return false
}

func blockIsJSONOnly(body *ast.BlockStmt) bool {
	if body == nil {
		return false
	}
	hasJSON := false
	hasHTML := false
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.BasicLit:
			if x.Kind == token.STRING {
				if s, err := strconv.Unquote(x.Value); err == nil {
					low := strings.ToLower(s)
					if strings.Contains(low, "application/json") {
						hasJSON = true
					}
					if strings.Contains(low, "text/html") || strings.Contains(low, "<html") || strings.Contains(low, "<div") || strings.Contains(low, "<h1") {
						hasHTML = true
					}
				}
			}
		case *ast.SelectorExpr:
			if id, ok := x.X.(*ast.Ident); ok {
				if (id.Name == "response" && x.Sel.Name == "JSON") ||
					(id.Name == "json" && (x.Sel.Name == "NewEncoder" || x.Sel.Name == "Marshal")) {
					hasJSON = true
				}
				if (id.Name == "response" && x.Sel.Name == "HTML") ||
					(id.Name == "ui" && x.Sel.Name == "Render") {
					hasHTML = true
				}
			}
		}
		return true
	})
	return hasJSON && !hasHTML
}

func collectLocalCalls(body *ast.BlockStmt) []string {
	if body == nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch fn := call.Fun.(type) {
		case *ast.Ident:
			if !seen[fn.Name] {
				seen[fn.Name] = true
				out = append(out, fn.Name)
			}
		case *ast.SelectorExpr:
			if !seen[fn.Sel.Name] {
				seen[fn.Sel.Name] = true
				out = append(out, fn.Sel.Name)
			}
		}
		return true
	})
	return out
}

func packageFuncHasNoStore(sp *scannedPackage, fn *funcInfo) bool {
	if fn == nil {
		return false
	}
	if fn.hasNoStore {
		return true
	}
	visited := map[*funcInfo]bool{fn: true}
	return helperSetsNoStore(sp, fn, visited, 0)
}

func helperSetsNoStore(sp *scannedPackage, fn *funcInfo, visited map[*funcInfo]bool, depth int) bool {
	if depth >= 3 {
		return false
	}
	for _, callee := range fn.calledHelpers {
		target, ok := sp.funcs[callee]
		if !ok || visited[target] {
			continue
		}
		visited[target] = true
		if target.hasNoStore {
			return true
		}
		if helperSetsNoStore(sp, target, visited, depth+1) {
			return true
		}
	}
	return false
}

func packageFuncHasFormActionHelper(sp *scannedPackage, fn *funcInfo) bool {
	if fn == nil {
		return false
	}
	if fn.hasFormActionHelper {
		return true
	}
	visited := map[*funcInfo]bool{fn: true}
	return helperHasFormAction(sp, fn, visited, 0)
}

func helperHasFormAction(sp *scannedPackage, fn *funcInfo, visited map[*funcInfo]bool, depth int) bool {
	if depth >= 3 {
		return false
	}
	for _, callee := range fn.calledHelpers {
		target, ok := sp.funcs[callee]
		if !ok || visited[target] {
			continue
		}
		visited[target] = true
		if target.hasFormActionHelper {
			return true
		}
		if helperHasFormAction(sp, target, visited, depth+1) {
			return true
		}
	}
	return false
}

func blockHasFormActionHelper(body *ast.BlockStmt, consts map[string]string) bool {
	if body == nil {
		return false
	}
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}
		switch x := n.(type) {
		case *ast.CallExpr:
			if sel := callSelector(x.Fun); sel != nil {
				switch sel.Sel.Name {
				case "SetFormAction", "AllowFormRedirect", "AllowCrossOriginFormAction", "WithFormAction", "WithFormActionFunc", "UpdateCSPFormAction":
					found = true
					return false
				}
			} else if id, ok := x.Fun.(*ast.Ident); ok {
				switch id.Name {
				case "SetFormAction", "AllowFormRedirect", "AllowCrossOriginFormAction", "WithFormAction", "WithFormActionFunc", "UpdateCSPFormAction":
					found = true
					return false
				}
			}
		case *ast.BasicLit:
			if x.Kind == token.STRING {
				if s, err := strconv.Unquote(x.Value); err == nil {
					if strings.Contains(strings.ToLower(s), "form-action") {
						found = true
						return false
					}
				}
			}
		case *ast.Ident:
			if v, ok := consts[x.Name]; ok && strings.Contains(strings.ToLower(v), "form-action") {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

func hasSafeLocalPathPrefix(s string) bool {
	return strings.HasPrefix(s, "/") && !strings.HasPrefix(s, "//") && !strings.HasPrefix(s, "/\\")
}

func isProvablyLocalRedirectExpr(expr ast.Expr, consts map[string]string, localSafe map[string]bool) bool {
	if expr == nil {
		return false
	}
	switch e := expr.(type) {
	case *ast.ParenExpr:
		return isProvablyLocalRedirectExpr(e.X, consts, localSafe)
	case *ast.BasicLit:
		if s, ok := evalStringExpr(e, consts); ok {
			return hasSafeLocalPathPrefix(s)
		}
		return false
	case *ast.Ident:
		if v, ok := consts[e.Name]; ok {
			return hasSafeLocalPathPrefix(v)
		}
		return localSafe[e.Name]
	case *ast.BinaryExpr:
		if e.Op == token.ADD {
			if s, ok := evalStringExpr(e, consts); ok {
				return hasSafeLocalPathPrefix(s)
			}
			return isProvablyLocalRedirectExpr(e.X, consts, localSafe)
		}
		return false
	case *ast.SelectorExpr:
		// r.URL.Path is always a same-origin path.
		if e.Sel.Name == "Path" {
			if inner, ok := e.X.(*ast.SelectorExpr); ok && inner.Sel.Name == "URL" {
				return true
			}
		}
		return false
	case *ast.CallExpr:
		if sel := callSelector(e.Fun); sel != nil {
			switch sel.Sel.Name {
			case "Sprintf":
				if len(e.Args) >= 1 {
					if formatStr, ok := evalStringExpr(e.Args[0], consts); ok {
						return hasSafeLocalPathPrefix(formatStr)
					}
				}
			case "Reverse":
				// Cicadel's URL reverser always produces local paths.
				return true
			case "RequestURI":
				if inner, ok := sel.X.(*ast.SelectorExpr); ok && inner.Sel.Name == "URL" {
					return true
				}
			case "Join":
				if len(e.Args) >= 1 {
					if id, ok := sel.X.(*ast.Ident); ok && (id.Name == "path" || id.Name == "filepath") {
						return isProvablyLocalRedirectExpr(e.Args[0], consts, localSafe)
					}
				}
			}
		}
		return false
	}
	return false
}

func findCrossOriginRedirects(fset *token.FileSet, body *ast.BlockStmt, consts map[string]string) []crossOriginRedirectHit {
	if body == nil {
		return nil
	}
	// Track simple local variable assignments so local-only variables like
	// `next := "/items/" + id` do not false-positive, while any variable
	// assigned a dynamic or external value in any branch fails safe.
	localSafe := map[string]bool{}
	localUnsafe := map[string]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		switch s := n.(type) {
		case *ast.AssignStmt:
			for i, rhs := range s.Rhs {
				if i >= len(s.Lhs) {
					continue
				}
				id, ok := s.Lhs[i].(*ast.Ident)
				if !ok || id.Name == "_" {
					continue
				}
				if isProvablyLocalRedirectExpr(rhs, consts, localSafe) {
					if !localUnsafe[id.Name] {
						localSafe[id.Name] = true
					}
				} else {
					localUnsafe[id.Name] = true
					delete(localSafe, id.Name)
				}
			}
		case *ast.ValueSpec:
			for i, val := range s.Values {
				if i >= len(s.Names) {
					continue
				}
				name := s.Names[i].Name
				if name == "_" {
					continue
				}
				if isProvablyLocalRedirectExpr(val, consts, localSafe) {
					if !localUnsafe[name] {
						localSafe[name] = true
					}
				} else {
					localUnsafe[name] = true
					delete(localSafe, name)
				}
			}
		}
		return true
	})

	var hits []crossOriginRedirectHit
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) < 3 {
			return true
		}
		sel := callSelector(call.Fun)
		if sel == nil || sel.Sel.Name != "Redirect" {
			return true
		}
		id, ok := sel.X.(*ast.Ident)
		if !ok || id.Name != "http" {
			return true
		}
		targetExpr := call.Args[2]
		if isProvablyLocalRedirectExpr(targetExpr, consts, localSafe) {
			return true
		}
		hits = append(hits, crossOriginRedirectHit{
			line:   fset.Position(call.Pos()).Line,
			target: summarizeExpr(targetExpr, consts),
		})
		return true
	})
	return hits
}

func summarizeExpr(expr ast.Expr, consts map[string]string) string {
	if s, ok := evalStringExpr(expr, consts); ok {
		return strconv.Quote(s)
	}
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		if x, ok := e.X.(*ast.Ident); ok {
			return x.Name + "." + e.Sel.Name
		}
		return e.Sel.Name
	case *ast.CallExpr:
		if sel := callSelector(e.Fun); sel != nil {
			if x, ok := sel.X.(*ast.Ident); ok {
				return x.Name + "." + sel.Sel.Name + "(...)"
			}
			return sel.Sel.Name + "(...)"
		}
		if id, ok := e.Fun.(*ast.Ident); ok {
			return id.Name + "(...)"
		}
	}
	return "dynamic redirect URL"
}

func makeCrossOriginFormRedirectAnomaly(file string, line int, workflowID, symbol, method, path, target string) Anomaly {
	route := strings.TrimSpace(method + " " + path)
	desc := symbol
	switch {
	case route != "" && symbol != "":
		desc = fmt.Sprintf("%s (%s)", route, symbol)
	case route != "":
		desc = route
	case symbol == "":
		desc = formatSourceLoc(file, line)
	}
	return Anomaly{
		Code:       CodeCrossOriginFormRedirect,
		File:       file,
		Line:       line,
		WorkflowID: workflowID,
		Symbol:     symbol,
		Method:     method,
		Path:       path,
		Message:    fmt.Sprintf("POST handler %s calls http.Redirect with non-local/external target (%s) without calling a Cicadel form-action CSP helper", desc, target),
		FixHint:    "In CSP Level 3 browsers, form-action 'self' blocks 302/303 cross-origin redirects returned from POST forms (OAuth consent, Stripe Checkout, SSO). Call security.AllowFormRedirect(w, targetURL) or security.SetFormAction(w, origins...) before http.Redirect, or wrap the route with security.AllowCrossOriginFormAction(origins...) / security.WithFormActionFunc(handler, origins...).",
	}
}

func scanPackageRoutesAndResources(fset *token.FileSet, sp *scannedPackage, pkgsByName map[string][]*scannedPackage, cat *Catalog, parts *[]scannedPart) {
	for _, sf := range sp.files {
		visitedCalls := map[*ast.CallExpr]bool{}
		var routes []*discoveredRoute
		localSpecVars := map[string]Spec{}
		localResConfigs := map[string]*ast.CompositeLit{}
		localRouteVars := map[string]*discoveredRoute{}

		for k, v := range sp.specVars {
			localSpecVars[k] = v
		}
		for k, v := range sp.resConfigVars {
			localResConfigs[k] = v
		}

		// Inspect top-level declarations to preserve doc comments on vars and functions.
		for _, decl := range sf.astFile.Decls {
			switch d := decl.(type) {
			case *ast.GenDecl:
				for _, gs := range d.Specs {
					vs, ok := gs.(*ast.ValueSpec)
					if !ok {
						continue
					}
					doc := vs.Doc
					if doc == nil {
						doc = d.Doc
					}
					for _, val := range vs.Values {
						scanExprForRoutesAndResources(
							fset, sf, sp, pkgsByName, val,
							routeContext{stmtDoc: doc}, nil,
							visitedCalls, localSpecVars, localResConfigs, localRouteVars,
							&routes, cat, parts,
						)
					}
				}
			case *ast.FuncDecl:
				if d.Body == nil {
					continue
				}
				enclosingFn := sp.funcs[(&funcInfo{name: d.Name.Name, recvType: receiverTypeName(d.Recv)}).symbolName()]
				// Create function-scoped copies of local variable tables.
				fnSpecVars := cloneMap(localSpecVars)
				fnResConfigs := cloneMap(localResConfigs)
				fnRouteVars := map[string]*discoveredRoute{}
				scanStmtList(
					fset, sf, sp, pkgsByName, d.Body.List,
					enclosingFn, visitedCalls, fnSpecVars, fnResConfigs, fnRouteVars,
					&routes, cat, parts,
				)
			}
		}

		// Finalize discovered routes in this file.
		for _, dr := range routes {
			finalizeDiscoveredRoute(sp, dr, cat, parts)
		}
	}
}

func scanStmtList(
	fset *token.FileSet,
	sf *scannedFile,
	sp *scannedPackage,
	pkgsByName map[string][]*scannedPackage,
	stmts []ast.Stmt,
	enclosingFn *funcInfo,
	visitedCalls map[*ast.CallExpr]bool,
	specVars map[string]Spec,
	resConfigs map[string]*ast.CompositeLit,
	routeVars map[string]*discoveredRoute,
	routes *[]*discoveredRoute,
	cat *Catalog,
	parts *[]scannedPart,
) {
	for _, stmt := range stmts {
		switch s := stmt.(type) {
		case *ast.AssignStmt:
			for i, rhs := range s.Rhs {
				var lhsName string
				if i < len(s.Lhs) {
					if id, ok := s.Lhs[i].(*ast.Ident); ok {
						lhsName = id.Name
					}
				}
				if lhsName != "" {
					if call, ok := rhs.(*ast.CallExpr); ok {
						if ws, ok := extractPartSpecFromCall(call, sf.workflowsAlias, sp.consts); ok {
							specVars[lhsName] = ws
							continue
						}
					}
					if lit, ok := unwrapCompositeLit(rhs); ok {
						if isWorkflowSpecType(lit.Type, sf.workflowsAlias) {
							if ws, ok := extractSpecFromCompositeLit(lit, sp.consts); ok {
								specVars[lhsName] = ws
								continue
							}
						} else if isResourceConfigType(lit.Type, sf.viewsAlias) {
							resConfigs[lhsName] = lit
							continue
						}
					}
				}
				before := len(*routes)
				if updated := tryMutateRouteVar(sf, sp, rhs, specVars, routeVars); updated != nil {
					if lhsName != "" {
						routeVars[lhsName] = updated
					}
					continue
				}
				scanExprForRoutesAndResources(
					fset, sf, sp, pkgsByName, rhs,
					routeContext{}, enclosingFn,
					visitedCalls, specVars, resConfigs, routeVars,
					routes, cat, parts,
				)
				if lhsName != "" && len(*routes) == before+1 {
					routeVars[lhsName] = (*routes)[before]
				}
			}
		case *ast.DeclStmt:
			if gd, ok := s.Decl.(*ast.GenDecl); ok {
				for _, gs := range gd.Specs {
					vs, ok := gs.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for i, val := range vs.Values {
						var lhsName string
						if i < len(vs.Names) {
							lhsName = vs.Names[i].Name
						}
						if lhsName != "" {
							if call, ok := val.(*ast.CallExpr); ok {
								if ws, ok := extractPartSpecFromCall(call, sf.workflowsAlias, sp.consts); ok {
									specVars[lhsName] = ws
									continue
								}
							}
							if lit, ok := unwrapCompositeLit(val); ok {
								if isWorkflowSpecType(lit.Type, sf.workflowsAlias) {
									if ws, ok := extractSpecFromCompositeLit(lit, sp.consts); ok {
										specVars[lhsName] = ws
										continue
									}
								} else if isResourceConfigType(lit.Type, sf.viewsAlias) {
									resConfigs[lhsName] = lit
									continue
								}
							}
						}
						scanExprForRoutesAndResources(
							fset, sf, sp, pkgsByName, val,
							routeContext{stmtDoc: vs.Doc}, enclosingFn,
							visitedCalls, specVars, resConfigs, routeVars,
							routes, cat, parts,
						)
					}
				}
			}
		case *ast.ReturnStmt:
			for _, res := range s.Results {
				scanExprForRoutesAndResources(
					fset, sf, sp, pkgsByName, res,
					routeContext{}, enclosingFn,
					visitedCalls, specVars, resConfigs, routeVars,
					routes, cat, parts,
				)
			}
		case *ast.ExprStmt:
			scanExprForRoutesAndResources(
				fset, sf, sp, pkgsByName, s.X,
				routeContext{}, enclosingFn,
				visitedCalls, specVars, resConfigs, routeVars,
				routes, cat, parts,
			)
		case *ast.BlockStmt:
			scanStmtList(fset, sf, sp, pkgsByName, s.List, enclosingFn, visitedCalls, specVars, resConfigs, routeVars, routes, cat, parts)
		case *ast.IfStmt:
			if s.Init != nil {
				scanStmtList(fset, sf, sp, pkgsByName, []ast.Stmt{s.Init}, enclosingFn, visitedCalls, specVars, resConfigs, routeVars, routes, cat, parts)
			}
			if s.Body != nil {
				scanStmtList(fset, sf, sp, pkgsByName, s.Body.List, enclosingFn, visitedCalls, specVars, resConfigs, routeVars, routes, cat, parts)
			}
			if s.Else != nil {
				scanStmtList(fset, sf, sp, pkgsByName, []ast.Stmt{s.Else}, enclosingFn, visitedCalls, specVars, resConfigs, routeVars, routes, cat, parts)
			}
		case *ast.ForStmt:
			if s.Body != nil {
				scanStmtList(fset, sf, sp, pkgsByName, s.Body.List, enclosingFn, visitedCalls, specVars, resConfigs, routeVars, routes, cat, parts)
			}
		case *ast.RangeStmt:
			if s.Body != nil {
				scanStmtList(fset, sf, sp, pkgsByName, s.Body.List, enclosingFn, visitedCalls, specVars, resConfigs, routeVars, routes, cat, parts)
			}
		case *ast.SwitchStmt:
			if s.Body != nil {
				for _, clause := range s.Body.List {
					if cc, ok := clause.(*ast.CaseClause); ok {
						scanStmtList(fset, sf, sp, pkgsByName, cc.Body, enclosingFn, visitedCalls, specVars, resConfigs, routeVars, routes, cat, parts)
					}
				}
			}
		}
	}
}

func tryMutateRouteVar(
	sf *scannedFile,
	sp *scannedPackage,
	expr ast.Expr,
	specVars map[string]Spec,
	routeVars map[string]*discoveredRoute,
) *discoveredRoute {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return nil
	}
	sel := callSelector(call.Fun)
	if sel == nil || !isAlias(sel.X, sf.urlsAlias, "urls") {
		return nil
	}
	if len(call.Args) == 0 {
		return nil
	}
	id, ok := call.Args[0].(*ast.Ident)
	if !ok {
		return nil
	}
	dr, ok := routeVars[id.Name]
	if !ok {
		return nil
	}
	switch sel.Sel.Name {
	case "LoginNotRequired":
		dr.loginNotRequired = true
		return dr
	case "WithWorkflow":
		if len(call.Args) >= 2 {
			if ws, ok := extractSpecFromExpr(call.Args[1], sp.consts, specVars); ok {
				dr.spec = &ws
			}
		}
		return dr
	case "WithWorkflowPart":
		if len(call.Args) >= 2 {
			if wfID, ok := evalStringExpr(call.Args[1], sp.consts); ok {
				var steps []string
				for _, arg := range call.Args[2:] {
					if s, ok := evalStringExpr(arg, sp.consts); ok {
						steps = append(steps, s)
					}
				}
				ws := PartSpec(wfID, steps...)
				dr.spec = &ws
			}
		}
		return dr
	case "InternalRoute":
		reason := ""
		if len(call.Args) >= 2 {
			reason, _ = evalStringExpr(call.Args[1], sp.consts)
		}
		dr.spec = &Spec{Internal: true, InternalReason: reason}
		return dr
	}
	return nil
}

func scanExprForRoutesAndResources(
	fset *token.FileSet,
	sf *scannedFile,
	sp *scannedPackage,
	pkgsByName map[string][]*scannedPackage,
	expr ast.Expr,
	ctx routeContext,
	enclosingFn *funcInfo,
	visitedCalls map[*ast.CallExpr]bool,
	specVars map[string]Spec,
	resConfigs map[string]*ast.CompositeLit,
	routeVars map[string]*discoveredRoute,
	routes *[]*discoveredRoute,
	cat *Catalog,
	parts *[]scannedPart,
) {
	if expr == nil {
		return
	}

	switch e := expr.(type) {
	case *ast.ParenExpr:
		scanExprForRoutesAndResources(fset, sf, sp, pkgsByName, e.X, ctx, enclosingFn, visitedCalls, specVars, resConfigs, routeVars, routes, cat, parts)

	case *ast.CompositeLit:
		for _, elt := range e.Elts {
			if kv, ok := elt.(*ast.KeyValueExpr); ok {
				scanExprForRoutesAndResources(fset, sf, sp, pkgsByName, kv.Value, ctx, enclosingFn, visitedCalls, specVars, resConfigs, routeVars, routes, cat, parts)
			} else {
				scanExprForRoutesAndResources(fset, sf, sp, pkgsByName, elt, ctx, enclosingFn, visitedCalls, specVars, resConfigs, routeVars, routes, cat, parts)
			}
		}

	case *ast.UnaryExpr:
		scanExprForRoutesAndResources(fset, sf, sp, pkgsByName, e.X, ctx, enclosingFn, visitedCalls, specVars, resConfigs, routeVars, routes, cat, parts)

	case *ast.FuncLit:
		if e.Body != nil {
			scanStmtList(fset, sf, sp, pkgsByName, e.Body.List, enclosingFn, visitedCalls, specVars, resConfigs, routeVars, routes, cat, parts)
		}

	case *ast.CallExpr:
		if visitedCalls[e] {
			return
		}
		visitedCalls[e] = true

		if sel := callSelector(e.Fun); sel != nil {
			// Check urls.* helpers
			if isAlias(sel.X, sf.urlsAlias, "urls") {
				switch sel.Sel.Name {
				case "Include":
					if len(e.Args) >= 2 {
						nextCtx := ctx
						if p, ok := evalStringExpr(e.Args[0], sp.consts); ok {
							nextCtx.prefix = joinURLPrefix(ctx.prefix, p)
						}
						if ns, ok := evalStringExpr(e.Args[1], sp.consts); ok && ns != "" {
							if nextCtx.namespace != "" {
								nextCtx.namespace = nextCtx.namespace + ":" + ns
							} else {
								nextCtx.namespace = ns
							}
						}
						for _, arg := range e.Args[2:] {
							if id, ok := arg.(*ast.Ident); ok {
								if dr, exists := routeVars[id.Name]; exists {
									applyIncludeToRoute(dr, nextCtx)
									continue
								}
							}
							scanExprForRoutesAndResources(fset, sf, sp, pkgsByName, arg, nextCtx, enclosingFn, visitedCalls, specVars, resConfigs, routeVars, routes, cat, parts)
						}
						return
					}
				case "LoginNotRequired":
					if len(e.Args) >= 1 {
						nextCtx := ctx
						nextCtx.loginNotRequired = true
						if id, ok := e.Args[0].(*ast.Ident); ok {
							if dr, exists := routeVars[id.Name]; exists {
								dr.loginNotRequired = true
								return
							}
						}
						scanExprForRoutesAndResources(fset, sf, sp, pkgsByName, e.Args[0], nextCtx, enclosingFn, visitedCalls, specVars, resConfigs, routeVars, routes, cat, parts)
						return
					}
				case "LoginNotRequiredRoutes":
					nextCtx := ctx
					nextCtx.loginNotRequired = true
					for _, arg := range e.Args {
						if id, ok := arg.(*ast.Ident); ok {
							if dr, exists := routeVars[id.Name]; exists {
								dr.loginNotRequired = true
								continue
							}
						}
						scanExprForRoutesAndResources(fset, sf, sp, pkgsByName, arg, nextCtx, enclosingFn, visitedCalls, specVars, resConfigs, routeVars, routes, cat, parts)
					}
					return
				case "WithWorkflow":
					if len(e.Args) >= 2 {
						nextCtx := ctx
						if ws, ok := extractSpecFromExpr(e.Args[1], sp.consts, specVars); ok {
							nextCtx.attachedSpec = &ws
						}
						if id, ok := e.Args[0].(*ast.Ident); ok {
							if dr, exists := routeVars[id.Name]; exists {
								if nextCtx.attachedSpec != nil {
									cp := nextCtx.attachedSpec.Clone()
									dr.spec = &cp
								}
								return
							}
						}
						scanExprForRoutesAndResources(fset, sf, sp, pkgsByName, e.Args[0], nextCtx, enclosingFn, visitedCalls, specVars, resConfigs, routeVars, routes, cat, parts)
						return
					}
				case "WithWorkflowPart":
					if len(e.Args) >= 2 {
						nextCtx := ctx
						if wfID, ok := evalStringExpr(e.Args[1], sp.consts); ok {
							var steps []string
							for _, arg := range e.Args[2:] {
								if s, ok := evalStringExpr(arg, sp.consts); ok {
									steps = append(steps, s)
								}
							}
							ws := PartSpec(wfID, steps...)
							nextCtx.attachedSpec = &ws
						}
						if id, ok := e.Args[0].(*ast.Ident); ok {
							if dr, exists := routeVars[id.Name]; exists {
								if nextCtx.attachedSpec != nil {
									cp := nextCtx.attachedSpec.Clone()
									dr.spec = &cp
								}
								return
							}
						}
						scanExprForRoutesAndResources(fset, sf, sp, pkgsByName, e.Args[0], nextCtx, enclosingFn, visitedCalls, specVars, resConfigs, routeVars, routes, cat, parts)
						return
					}
				case "InternalRoute":
					if len(e.Args) >= 1 {
						reason := ""
						if len(e.Args) >= 2 {
							reason, _ = evalStringExpr(e.Args[1], sp.consts)
						}
						nextCtx := ctx
						nextCtx.attachedSpec = &Spec{Internal: true, InternalReason: reason}
						if id, ok := e.Args[0].(*ast.Ident); ok {
							if dr, exists := routeVars[id.Name]; exists {
								cp := nextCtx.attachedSpec.Clone()
								dr.spec = &cp
								return
							}
						}
						scanExprForRoutesAndResources(fset, sf, sp, pkgsByName, e.Args[0], nextCtx, enclosingFn, visitedCalls, specVars, resConfigs, routeVars, routes, cat, parts)
						return
					}
				case "Path":
					if len(e.Args) >= 4 {
						dr := extractDiscoveredRoute(fset, sf, sp, pkgsByName, e, ctx)
						*routes = append(*routes, dr)
						return
					}
				}
			}

			// Check views.NewResource[T](cfg)
			if isAlias(sel.X, sf.viewsAlias, "views") && sel.Sel.Name == "NewResource" && len(e.Args) >= 1 {
				scanNewResourceCall(fset, sf, sp, e, ctx, enclosingFn, specVars, resConfigs, cat, parts)
				return
			}
		}

		// Recurse into arguments of arbitrary calls (such as append, cicadel.New, etc.).
		for _, arg := range e.Args {
			scanExprForRoutesAndResources(fset, sf, sp, pkgsByName, arg, ctx, enclosingFn, visitedCalls, specVars, resConfigs, routeVars, routes, cat, parts)
		}
	}
}

func applyIncludeToRoute(dr *discoveredRoute, ctx routeContext) {
	if ctx.prefix != "" {
		dr.path = joinURLPrefix(ctx.prefix, dr.path)
	}
	if ctx.namespace != "" && dr.routeName != "" && !strings.HasPrefix(dr.routeName, ctx.namespace+":") {
		dr.routeName = ctx.namespace + ":" + dr.routeName
	}
	if ctx.loginNotRequired {
		dr.loginNotRequired = true
	}
	if ctx.attachedSpec != nil && dr.spec == nil {
		cp := ctx.attachedSpec.Clone()
		dr.spec = &cp
	}
}

func extractDiscoveredRoute(
	fset *token.FileSet,
	sf *scannedFile,
	sp *scannedPackage,
	pkgsByName map[string][]*scannedPackage,
	call *ast.CallExpr,
	ctx routeContext,
) *discoveredRoute {
	method, _ := evalStringExpr(call.Args[0], sp.consts)
	rawPath, _ := evalStringExpr(call.Args[1], sp.consts)
	rawName, _ := evalStringExpr(call.Args[2], sp.consts)

	fullPath := rawPath
	if ctx.prefix != "" {
		fullPath = joinURLPrefix(ctx.prefix, rawPath)
	}
	fullName := rawName
	if ctx.namespace != "" && rawName != "" {
		fullName = ctx.namespace + ":" + rawName
	}

	dr := &discoveredRoute{
		method:           method,
		path:             fullPath,
		routeName:        fullName,
		file:             sf.relPath,
		line:             fset.Position(call.Pos()).Line,
		module:           sp.moduleName,
		loginNotRequired: ctx.loginNotRequired,
	}

	// Resolve handler expression, unwrapping explicit form-action CSP wrappers.
	handlerExpr, hasFormActionWrap := unwrapFormActionWrapper(call.Args[3])
	dr.hasFormActionWrapper = hasFormActionWrap
	if fl, ok := handlerExpr.(*ast.FuncLit); ok {
		dr.inlineBody = fl.Body
		dr.inlineHasNoStore = blockSetsNoStore(fl.Body, sp.consts)
		dr.inlineIsJSONOnly = blockIsJSONOnly(fl.Body)
		dr.inlineHasFormAction = blockHasFormActionHelper(fl.Body, sp.consts)
		dr.inlineCrossOriginRedirects = findCrossOriginRedirects(fset, fl.Body, sp.consts)
	} else {
		fn, sym, targetPkg := resolveHandlerFunc(sf, sp, pkgsByName, handlerExpr)
		dr.symbol = sym
		dr.handlerFunc = fn
		dr.handlerPkg = targetPkg
		if fn != nil {
			fn.mountedByRoute = true
			if targetPkg != nil && targetPkg.moduleName != "" {
				dr.module = targetPkg.moduleName
			}
		}
	}

	// Resolve workflow spec (priority: typed WithWorkflow/InternalRoute > stmtDoc > handler doc).
	switch {
	case ctx.attachedSpec != nil:
		cp := ctx.attachedSpec.Clone()
		dr.spec = &cp
	case ctx.stmtDoc != nil:
		if parsed, ok := ParseCommentGroup(ctx.stmtDoc); ok {
			dr.spec = &parsed
		}
	}
	if dr.spec == nil && dr.handlerFunc != nil && dr.handlerFunc.hasDocSpec {
		cp := dr.handlerFunc.parsedSpec.Clone()
		dr.spec = &cp
		if dr.handlerFunc.file != "" {
			dr.file = dr.handlerFunc.file
			dr.line = dr.handlerFunc.line
		}
	}

	return dr
}

func unwrapFormActionWrapper(expr ast.Expr) (ast.Expr, bool) {
	if expr == nil {
		return nil, false
	}
	switch e := expr.(type) {
	case *ast.ParenExpr:
		return unwrapFormActionWrapper(e.X)
	case *ast.SelectorExpr:
		// security.WithFormAction(h, ...).ServeHTTP or security.AllowCrossOriginFormAction(...)(h).ServeHTTP
		if e.Sel.Name == "ServeHTTP" {
			if inner, ok := unwrapFormActionWrapper(e.X); ok {
				return inner, true
			}
		}
	case *ast.CallExpr:
		if sel := callSelector(e.Fun); sel != nil {
			switch sel.Sel.Name {
			case "WithFormAction", "WithFormActionFunc":
				if len(e.Args) >= 1 {
					return e.Args[0], true
				}
			}
		}
		// security.AllowCrossOriginFormAction(...)(handler)
		if innerCall, ok := e.Fun.(*ast.CallExpr); ok && len(e.Args) == 1 {
			if sel := callSelector(innerCall.Fun); sel != nil && sel.Sel.Name == "AllowCrossOriginFormAction" {
				return e.Args[0], true
			}
		}
	}
	return expr, false
}

func resolveHandlerFunc(
	sf *scannedFile,
	sp *scannedPackage,
	pkgsByName map[string][]*scannedPackage,
	expr ast.Expr,
) (*funcInfo, string, *scannedPackage) {
	switch e := expr.(type) {
	case *ast.ParenExpr:
		return resolveHandlerFunc(sf, sp, pkgsByName, e.X)
	case *ast.Ident:
		return sp.funcs[e.Name], e.Name, sp
	case *ast.CallExpr:
		// E.g. h.handleList() or makeHandler(db) or http.HandlerFunc(handleList)
		if sel := callSelector(e.Fun); sel != nil {
			if id, ok := sel.X.(*ast.Ident); ok && id.Name == "http" && sel.Sel.Name == "HandlerFunc" && len(e.Args) == 1 {
				return resolveHandlerFunc(sf, sp, pkgsByName, e.Args[0])
			}
		}
		return resolveHandlerFunc(sf, sp, pkgsByName, e.Fun)
	case *ast.SelectorExpr:
		if id, ok := e.X.(*ast.Ident); ok {
			sym := id.Name + "." + e.Sel.Name
			// Check if id is an imported sibling package in this repo.
			if impPath, imported := sf.importsByAlias[id.Name]; imported {
				basePkg := filepath.Base(impPath)
				for _, cand := range pkgsByName[basePkg] {
					if fn, ok := cand.funcs[e.Sel.Name]; ok {
						return fn, sym, cand
					}
				}
				return nil, sym, nil
			}
			// Otherwise receiver method in the same package.
			if fn, ok := sp.funcs[sym]; ok {
				return fn, sym, sp
			}
			if fn, ok := sp.funcs[e.Sel.Name]; ok {
				return fn, fn.symbolName(), sp
			}
			return nil, sym, sp
		}
		if fn, ok := sp.funcs[e.Sel.Name]; ok {
			return fn, fn.symbolName(), sp
		}
		return nil, e.Sel.Name, sp
	}
	return nil, "", sp
}

func finalizeDiscoveredRoute(sp *scannedPackage, dr *discoveredRoute, cat *Catalog, parts *[]scannedPart) {
	if dr.spec == nil {
		u := UnannotatedTarget{
			Kind:             "route",
			Module:           dr.module,
			Method:           dr.method,
			Path:             dr.path,
			RouteName:        dr.routeName,
			Symbol:           dr.symbol,
			File:             dr.file,
			Line:             dr.line,
			LoginNotRequired: dr.loginNotRequired,
		}
		if dr.handlerFunc != nil {
			u.HandlerFile = dr.handlerFunc.file
			u.HandlerLine = dr.handlerFunc.line
		}
		cat.Unannotated = append(cat.Unannotated, u)
		// Even without a workflow spec, check authenticated HTML no-store and cross-origin POST redirects.
		checkRouteNoStore(sp, dr, "", false, cat)
		checkRouteCrossOriginFormRedirect(sp, dr, "", cat)
		return
	}

	spec := dr.spec.Clone()
	if spec.Module == "" {
		spec.Module = dr.module
	}
	if spec.Method == "" {
		spec.Method = dr.method
	}
	if spec.Path == "" {
		spec.Path = dr.path
	}
	if spec.RouteName == "" {
		spec.RouteName = dr.routeName
	}
	if spec.Symbol == "" {
		spec.Symbol = dr.symbol
	}
	if spec.File == "" {
		spec.File = dr.file
	}
	if spec.Line == 0 {
		spec.Line = dr.line
	}
	if spec.Internal {
		cat.Internal = append(cat.Internal, spec)
		return
	}
	if spec.PartOf != "" {
		cat.Parts = append(cat.Parts, spec)
		var hf string
		var hl int
		if dr.handlerFunc != nil {
			hf = dr.handlerFunc.file
			hl = dr.handlerFunc.line
		}
		*parts = append(*parts, scannedPart{
			spec:        spec,
			sp:          sp,
			dr:          dr,
			handlerFile: hf,
			handlerLine: hl,
		})
		return
	}
	if spec.Title == "" {
		spec.Title = DeriveTitle(spec.Symbol, spec.RouteName, spec.Path)
	}
	if spec.AuthSummary == "" {
		if dr.loginNotRequired {
			spec.AuthSummary = "public (LoginNotRequired)"
		} else {
			spec.AuthSummary = "authenticated"
		}
	}

	// Pre-E2E parity check: public role vs LoginNotRequired.
	hasPublic := slices.Contains(spec.Roles, "public")
	if hasPublic && !dr.loginNotRequired {
		cat.Anomalies = append(cat.Anomalies, Anomaly{
			Code:       CodePublicRoleMismatch,
			File:       spec.File,
			Line:       spec.Line,
			WorkflowID: spec.ID,
			Symbol:     spec.Symbol,
			Method:     spec.Method,
			Path:       spec.Path,
			Message:    fmt.Sprintf("workflow %s declares role=public on %s %s without urls.LoginNotRequired", spec.ID, spec.Method, spec.Path),
			FixHint:    "Wrap the route in urls.LoginNotRequired(...) or remove role=public if authentication is required.",
		})
	} else if !hasPublic && dr.loginNotRequired && len(spec.Roles) > 0 {
		cat.Anomalies = append(cat.Anomalies, Anomaly{
			Code:       CodePublicRoleMismatch,
			File:       spec.File,
			Line:       spec.Line,
			WorkflowID: spec.ID,
			Symbol:     spec.Symbol,
			Method:     spec.Method,
			Path:       spec.Path,
			Message:    fmt.Sprintf("route %s %s uses urls.LoginNotRequired but workflow %s only declares non-public roles (%s)", spec.Method, spec.Path, spec.ID, strings.Join(spec.Roles, ", ")),
			FixHint:    "Remove urls.LoginNotRequired or include role=public if anonymous access is intentional.",
		})
	}

	checkRouteNoStore(sp, dr, spec.ID, hasPublic, cat)
	checkRouteCrossOriginFormRedirect(sp, dr, spec.ID, cat)
	cat.Workflows = append(cat.Workflows, spec)
}

func checkRouteCrossOriginFormRedirect(sp *scannedPackage, dr *discoveredRoute, workflowID string, cat *Catalog) {
	if !strings.EqualFold(dr.method, "POST") {
		return
	}
	if dr.hasFormActionWrapper {
		return
	}
	if dr.handlerFunc != nil {
		if len(dr.handlerFunc.crossOriginRedirects) == 0 {
			return
		}
		targetPkg := sp
		if dr.handlerPkg != nil {
			targetPkg = dr.handlerPkg
		}
		if packageFuncHasFormActionHelper(targetPkg, dr.handlerFunc) {
			return
		}
		for _, hit := range dr.handlerFunc.crossOriginRedirects {
			cat.Anomalies = append(cat.Anomalies, makeCrossOriginFormRedirectAnomaly(
				dr.handlerFunc.file, hit.line, workflowID, dr.symbol, dr.method, dr.path, hit.target,
			))
		}
		return
	}
	if dr.inlineBody != nil && len(dr.inlineCrossOriginRedirects) > 0 && !dr.inlineHasFormAction {
		for _, hit := range dr.inlineCrossOriginRedirects {
			cat.Anomalies = append(cat.Anomalies, makeCrossOriginFormRedirectAnomaly(
				dr.file, hit.line, workflowID, dr.routeName, dr.method, dr.path, hit.target,
			))
		}
	}
}

func checkRouteNoStore(sp *scannedPackage, dr *discoveredRoute, workflowID string, isPublicRole bool, cat *Catalog) {
	if dr.loginNotRequired || isPublicRole {
		return
	}
	if strings.HasPrefix(dr.path, "/api/") {
		return
	}
	if dr.handlerFunc != nil {
		if dr.handlerFunc.body == nil || dr.handlerFunc.isJSONOnly {
			return
		}
		targetPkg := sp
		if dr.handlerPkg != nil {
			targetPkg = dr.handlerPkg
		}
		if !packageFuncHasNoStore(targetPkg, dr.handlerFunc) {
			cat.Anomalies = append(cat.Anomalies, Anomaly{
				Code:       CodeMissingNoStore,
				File:       dr.handlerFunc.file,
				Line:       dr.handlerFunc.line,
				WorkflowID: workflowID,
				Symbol:     dr.symbol,
				Method:     dr.method,
				Path:       dr.path,
				Message:    fmt.Sprintf("authenticated HTML route %s %s (%s) does not set Cache-Control: no-store", dr.method, dr.path, dr.symbol),
				FixHint:    `Set w.Header().Set("Cache-Control", "no-store") in the handler or use views.NewResource.`,
			})
		}
		return
	}
	if dr.inlineBody != nil && !dr.inlineIsJSONOnly && !dr.inlineHasNoStore {
		cat.Anomalies = append(cat.Anomalies, Anomaly{
			Code:       CodeMissingNoStore,
			File:       dr.file,
			Line:       dr.line,
			WorkflowID: workflowID,
			Symbol:     dr.routeName,
			Method:     dr.method,
			Path:       dr.path,
			Message:    fmt.Sprintf("authenticated HTML route %s %s does not set Cache-Control: no-store", dr.method, dr.path),
			FixHint:    `Set w.Header().Set("Cache-Control", "no-store") in the handler or use views.NewResource.`,
		})
	}
}

type scannedAction struct {
	name       string
	collection bool
	workflow   *Spec
	line       int
}

func scanNewResourceCall(
	fset *token.FileSet,
	sf *scannedFile,
	sp *scannedPackage,
	call *ast.CallExpr,
	ctx routeContext,
	enclosingFn *funcInfo,
	specVars map[string]Spec,
	resConfigs map[string]*ast.CompositeLit,
	cat *Catalog,
	parts *[]scannedPart,
) {
	var cfgLit *ast.CompositeLit
	switch arg := call.Args[0].(type) {
	case *ast.Ident:
		cfgLit = resConfigs[arg.Name]
	default:
		cfgLit, _ = unwrapCompositeLit(arg)
	}
	if cfgLit == nil {
		return
	}

	line := fset.Position(call.Pos()).Line
	var prefix, namespace, title, param string
	var hasScope, hasPolicy, hasAuthorize, hasCSRF bool
	var typedSpec *Spec
	var actions []scannedAction

	for _, elt := range cfgLit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		key, ok := kv.Key.(*ast.Ident)
		if !ok {
			continue
		}
		switch key.Name {
		case "Prefix":
			prefix, _ = evalStringExpr(kv.Value, sp.consts)
		case "Namespace":
			namespace, _ = evalStringExpr(kv.Value, sp.consts)
		case "Title":
			title, _ = evalStringExpr(kv.Value, sp.consts)
		case "Param":
			param, _ = evalStringExpr(kv.Value, sp.consts)
		case "Scope":
			hasScope = !isNilIdent(kv.Value)
		case "Policy":
			hasPolicy = !isNilIdent(kv.Value)
		case "Authorize":
			hasAuthorize = !isNilIdent(kv.Value)
		case "CSRFToken":
			hasCSRF = !isNilIdent(kv.Value)
		case "Workflow":
			if ws, ok := extractSpecFromExpr(kv.Value, sp.consts, specVars); ok {
				typedSpec = &ws
			}
		case "Actions":
			actions = extractResourceActions(fset, kv.Value, sp.consts, specVars)
		}
	}
	if param == "" {
		param = "id"
	}

	// Resolve workflow spec: typed ResourceConfig.Workflow > stmtDoc > enclosingFunc doc.
	var resSpec *Spec
	switch {
	case typedSpec != nil:
		resSpec = typedSpec
	case ctx.stmtDoc != nil:
		if parsed, ok := ParseCommentGroup(ctx.stmtDoc); ok {
			resSpec = &parsed
		}
	case enclosingFn != nil && enclosingFn.hasDocSpec:
		cp := enclosingFn.parsedSpec.Clone()
		resSpec = &cp
		enclosingFn.consumedByRes = true
	}

	resID := ""
	resSym := namespace
	if enclosingFn != nil {
		resSym = enclosingFn.symbolName()
	}
	if resSpec != nil {
		resID = resSpec.ID
	}

	// Pre-E2E RBAC checks on views.ResourceConfig.
	if !hasScope {
		cat.Anomalies = append(cat.Anomalies, Anomaly{
			Code:       CodeMissingScope,
			File:       sf.relPath,
			Line:       line,
			WorkflowID: resID,
			Symbol:     resSym,
			Method:     "CRUD",
			Path:       prefix,
			Message:    fmt.Sprintf("views.ResourceConfig for %q is missing Scope", firstNonEmpty(namespace, prefix, resSym)),
			FixHint:    "Provide a fail-closed Scope function on views.ResourceConfig[T].",
		})
	}
	if !hasPolicy && !hasAuthorize {
		cat.Anomalies = append(cat.Anomalies, Anomaly{
			Code:       CodeMissingAuth,
			File:       sf.relPath,
			Line:       line,
			WorkflowID: resID,
			Symbol:     resSym,
			Method:     "CRUD",
			Path:       prefix,
			Message:    fmt.Sprintf("views.ResourceConfig for %q is missing Policy and Authorize", firstNonEmpty(namespace, prefix, resSym)),
			FixHint:    "Provide a Policy or Authorize function on views.ResourceConfig[T].",
		})
	}
	if !hasCSRF {
		cat.Anomalies = append(cat.Anomalies, Anomaly{
			Code:       CodeMissingCSRF,
			File:       sf.relPath,
			Line:       line,
			WorkflowID: resID,
			Symbol:     resSym,
			Method:     "CRUD",
			Path:       prefix,
			Message:    fmt.Sprintf("views.ResourceConfig for %q is missing CSRFToken", firstNonEmpty(namespace, prefix, resSym)),
			FixHint:    "Provide CSRFToken on views.ResourceConfig[T] for fail-closed HTML form and action protection.",
		})
	}

	if resSpec == nil {
		cat.Unannotated = append(cat.Unannotated, UnannotatedTarget{
			Kind:      "resource",
			Module:    sp.moduleName,
			Method:    "CRUD",
			Path:      prefix,
			RouteName: namespace,
			Symbol:    resSym,
			File:      sf.relPath,
			Line:      line,
		})
	} else {
		spec := resSpec.Clone()
		if spec.Module == "" {
			spec.Module = sp.moduleName
		}
		if spec.Method == "" {
			spec.Method = "CRUD"
		}
		if spec.Path == "" {
			spec.Path = prefix
		}
		if spec.RouteName == "" {
			spec.RouteName = namespace
		}
		if spec.Symbol == "" {
			spec.Symbol = resSym
		}
		if spec.File == "" {
			spec.File = sf.relPath
		}
		if spec.Line == 0 {
			spec.Line = line
		}
		if spec.Title == "" && !spec.Internal {
			if title != "" {
				spec.Title = title
			} else {
				spec.Title = DeriveTitle(spec.Symbol, spec.RouteName, spec.Path)
			}
		}
		if spec.AuthSummary == "" && !spec.Internal {
			spec.AuthSummary = summarizeResourceAuth(hasScope, hasPolicy, hasAuthorize, hasCSRF)
		}
		if spec.Internal {
			cat.Internal = append(cat.Internal, spec)
		} else if spec.PartOf != "" {
			cat.Parts = append(cat.Parts, spec)
			*parts = append(*parts, scannedPart{
				spec:        spec,
				sp:          sp,
				handlerFile: spec.File,
				handlerLine: spec.Line,
			})
		} else {
			cat.Workflows = append(cat.Workflows, spec)
		}
	}

	// Register any actions with explicit Workflow specs.
	cleanPrefix := strings.TrimRight(prefix, "/")
	for _, act := range actions {
		if act.workflow == nil {
			continue
		}
		spec := act.workflow.Clone()
		if spec.Module == "" {
			spec.Module = sp.moduleName
		}
		if spec.Method == "" {
			spec.Method = "POST"
		}
		if spec.Path == "" && cleanPrefix != "" && act.name != "" {
			if act.collection {
				spec.Path = cleanPrefix + "/actions/" + act.name
			} else {
				spec.Path = cleanPrefix + "/{" + param + "}/" + act.name
			}
		}
		if spec.RouteName == "" && namespace != "" && act.name != "" {
			spec.RouteName = namespace + ":action:" + act.name
		}
		if spec.Symbol == "" && act.name != "" {
			spec.Symbol = firstNonEmpty(namespace, resSym) + ":action:" + act.name
		}
		if spec.File == "" {
			spec.File = sf.relPath
		}
		if spec.Line == 0 {
			spec.Line = act.line
		}
		if spec.Title == "" && !spec.Internal && spec.PartOf == "" {
			spec.Title = DeriveTitle(act.name, spec.RouteName, spec.Path)
		}
		if spec.AuthSummary == "" && !spec.Internal && spec.PartOf == "" {
			spec.AuthSummary = summarizeResourceAuth(hasScope, hasPolicy, hasAuthorize, hasCSRF)
		}
		if spec.Internal {
			cat.Internal = append(cat.Internal, spec)
		} else if spec.PartOf != "" {
			cat.Parts = append(cat.Parts, spec)
			*parts = append(*parts, scannedPart{
				spec:        spec,
				sp:          sp,
				handlerFile: spec.File,
				handlerLine: spec.Line,
			})
		} else {
			cat.Workflows = append(cat.Workflows, spec)
		}
	}
}

func extractResourceActions(fset *token.FileSet, expr ast.Expr, consts map[string]string, specVars map[string]Spec) []scannedAction {
	lit, ok := expr.(*ast.CompositeLit)
	if !ok {
		return nil
	}
	var out []scannedAction
	for _, elt := range lit.Elts {
		actLit, ok := elt.(*ast.CompositeLit)
		if !ok {
			continue
		}
		act := scannedAction{
			line: fset.Position(actLit.Pos()).Line,
		}
		for _, field := range actLit.Elts {
			kv, ok := field.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			key, ok := kv.Key.(*ast.Ident)
			if !ok {
				continue
			}
			switch key.Name {
			case "Name":
				act.name, _ = evalStringExpr(kv.Value, consts)
			case "Collection":
				act.collection, _ = evalBoolExpr(kv.Value)
			case "Workflow":
				if ws, ok := extractSpecFromExpr(kv.Value, consts, specVars); ok {
					act.workflow = &ws
				}
			}
		}
		out = append(out, act)
	}
	return out
}

func summarizeResourceAuth(hasScope, hasPolicy, hasAuthorize, hasCSRF bool) string {
	var parts []string
	if hasScope {
		parts = append(parts, "Scope")
	}
	if hasPolicy {
		parts = append(parts, "Policy")
	}
	if hasAuthorize {
		parts = append(parts, "Authorize")
	}
	if hasCSRF {
		parts = append(parts, "CSRF")
	}
	if len(parts) == 0 {
		return "unprotected resource"
	}
	return "views.Resource (" + strings.Join(parts, " + ") + ")"
}

var browserMutationMethods = map[string]bool{
	"Click":         true,
	"Fill":          true,
	"FillForm":      true,
	"SelectOption":  true,
	"Submit":        true,
	"SubmitForm":    true,
	"ConfirmAction": true,
	"PressKey":      true,
	"InsertText":    true,
	"ClickAt":       true,
}

type testFuncInfo struct {
	name             string
	recvType         string
	file             string
	hasDirectMutCall bool
	calledHelpers    []string
}

func (f *testFuncInfo) symbolName() string {
	if f.recvType != "" {
		return f.recvType + "." + f.name
	}
	return f.name
}

func blockHasBrowserMutation(body *ast.BlockStmt) bool {
	if body == nil {
		return false
	}
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if sel := callSelector(call.Fun); sel != nil {
			if browserMutationMethods[sel.Sel.Name] {
				found = true
				return false
			}
		} else if id, ok := call.Fun.(*ast.Ident); ok {
			if browserMutationMethods[id.Name] {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

func testFuncHasMutation(funcs map[string]*testFuncInfo, name string, visited map[*testFuncInfo]bool, depth int) bool {
	if depth >= 6 || name == "" {
		return false
	}
	fn, ok := funcs[name]
	if !ok || fn == nil || visited[fn] {
		return false
	}
	visited[fn] = true
	if fn.hasDirectMutCall {
		return true
	}
	for _, callee := range fn.calledHelpers {
		if testFuncHasMutation(funcs, callee, visited, depth+1) {
			return true
		}
	}
	return false
}

func scanPackageTestFilesE2E(fset *token.FileSet, sp *scannedPackage) []E2ELink {
	if len(sp.testFiles) == 0 {
		return nil
	}
	testFuncs := map[string]*testFuncInfo{}
	funcsByFile := map[string][]*testFuncInfo{}
	for _, tf := range sp.testFiles {
		for _, decl := range tf.astFile.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			info := &testFuncInfo{
				name:             fd.Name.Name,
				recvType:         receiverTypeName(fd.Recv),
				file:             tf.relPath,
				hasDirectMutCall: blockHasBrowserMutation(fd.Body),
				calledHelpers:    collectLocalCalls(fd.Body),
			}
			key := info.symbolName()
			testFuncs[key] = info
			if info.recvType != "" {
				if _, exists := testFuncs[info.name]; !exists {
					testFuncs[info.name] = info
				}
			}
			funcsByFile[tf.relPath] = append(funcsByFile[tf.relPath], info)
		}
	}

	var links []E2ELink
	for _, tf := range sp.testFiles {
		fileLinks := scanTestFileE2E(fset, tf)
		for i := range fileLinks {
			link := &fileLinks[i]
			if link.Kind != E2EKindBrowser && link.Kind != E2EKindComment {
				continue
			}
			if link.TestName != "" {
				link.HasMutationInteraction = testFuncHasMutation(testFuncs, link.TestName, map[*testFuncInfo]bool{}, 0)
			} else {
				for _, fn := range funcsByFile[tf.relPath] {
					if strings.HasPrefix(fn.name, "Test") && testFuncHasMutation(testFuncs, fn.symbolName(), map[*testFuncInfo]bool{}, 0) {
						link.HasMutationInteraction = true
						break
					}
				}
			}
		}
		links = append(links, fileLinks...)
	}
	return links
}

func scanTestFileE2E(fset *token.FileSet, tf *scannedFile) []E2ELink {
	var links []E2ELink

	// Collect test function line ranges for attributing comments and calls.
	type funcRange struct {
		name      string
		startLine int
		endLine   int
	}
	var funcRanges []funcRange
	for _, decl := range tf.astFile.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		funcRanges = append(funcRanges, funcRange{
			name:      fd.Name.Name,
			startLine: fset.Position(fd.Pos()).Line,
			endLine:   fset.Position(fd.End()).Line,
		})
	}
	findTestNameForLine := func(line int) string {
		// Inside a function body?
		for _, fr := range funcRanges {
			if line >= fr.startLine && line <= fr.endLine {
				return fr.name
			}
		}
		// Doc comment immediately above a function?
		for _, fr := range funcRanges {
			if line < fr.startLine && fr.startLine-line <= 10 {
				return fr.name
			}
		}
		return ""
	}

	// 1. Scan all comment groups for `// cicadel:e2e WORKFLOW-ID`.
	for _, cg := range tf.astFile.Comments {
		for _, hit := range ParseE2EComments(fset, cg) {
			links = append(links, E2ELink{
				WorkflowID: hit.WorkflowID,
				TestName:   findTestNameForLine(hit.Line),
				File:       tf.relPath,
				Line:       hit.Line,
				Kind:       E2EKindComment,
			})
		}
	}

	// Collect string constants in test file for resolving ID constants.
	testConsts := map[string]string{}
	for _, decl := range tf.astFile.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || (gd.Tok != token.CONST && gd.Tok != token.VAR) {
			continue
		}
		for _, spec := range gd.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, name := range vs.Names {
				if i < len(vs.Values) {
					if s, ok := evalStringExpr(vs.Values[i], testConsts); ok {
						testConsts[name.Name] = s
					}
				}
			}
		}
	}

	// 2. Scan function bodies for e2e.Workflow(...), *.Workflow(...), and workflows.Link(...).
	for _, decl := range tf.astFile.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok || fd.Body == nil {
			continue
		}
		testName := fd.Name.Name
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			line := fset.Position(call.Pos()).Line
			if sel := callSelector(call.Fun); sel != nil {
				if isAlias(sel.X, tf.workflowsAlias, "workflows") && sel.Sel.Name == "Link" && len(call.Args) >= 1 {
					if id, ok := evalStringExpr(call.Args[0], testConsts); ok && id != "" {
						links = append(links, E2ELink{
							WorkflowID: id,
							TestName:   testName,
							File:       tf.relPath,
							Line:       line,
							Kind:       E2EKindLink,
						})
					}
					return true
				}
				if sel.Sel.Name == "Workflow" {
					if id := extractWorkflowIDFromCallArgs(call.Args, testConsts); id != "" {
						links = append(links, E2ELink{
							WorkflowID: id,
							TestName:   testName,
							File:       tf.relPath,
							Line:       line,
							Kind:       E2EKindBrowser,
						})
					}
					return true
				}
			} else if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "Workflow" {
				if wfID := extractWorkflowIDFromCallArgs(call.Args, testConsts); wfID != "" {
					links = append(links, E2ELink{
						WorkflowID: wfID,
						TestName:   testName,
						File:       tf.relPath,
						Line:       line,
						Kind:       E2EKindBrowser,
					})
				}
			}
			return true
		})
	}

	return links
}

func extractWorkflowIDFromCallArgs(args []ast.Expr, consts map[string]string) string {
	// First prefer a struct literal with an ID field (e.g. e2e.WorkflowMeta{ID: "ADMIN-01"}).
	for _, arg := range args {
		if lit, ok := unwrapCompositeLit(arg); ok {
			for _, elt := range lit.Elts {
				kv, ok := elt.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				if key, ok := kv.Key.(*ast.Ident); ok && key.Name == "ID" {
					if s, ok := evalStringExpr(kv.Value, consts); ok && s != "" {
						return s
					}
				}
			}
		}
	}
	// Fall back to the first string argument (e.g. Workflow(t, "ADMIN-01", ...) or Workflow("ADMIN-01", ...)).
	for _, arg := range args {
		if s, ok := evalStringExpr(arg, consts); ok && s != "" {
			return s
		}
	}
	return ""
}

func finalizeCatalog(cat *Catalog, scannedParts []scannedPart) {
	// Deduplicate and sort E2E links.
	cat.E2ELinks = dedupeAndSortE2ELinks(cat.E2ELinks)

	// Sort workflows deterministically before handoff role resolution and E2E linking.
	sort.Slice(cat.Workflows, func(i, j int) bool {
		a, b := cat.Workflows[i], cat.Workflows[j]
		if a.ID != b.ID {
			return a.ID < b.ID
		}
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		if a.Symbol != b.Symbol {
			return a.Symbol < b.Symbol
		}
		return a.Path < b.Path
	})

	sort.Slice(cat.Parts, func(i, j int) bool {
		a, b := cat.Parts[i], cat.Parts[j]
		if a.PartOf != b.PartOf {
			return a.PartOf < b.PartOf
		}
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		if a.Method != b.Method {
			return a.Method < b.Method
		}
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		return a.Symbol < b.Symbol
	})

	sort.Slice(cat.Internal, func(i, j int) bool {
		a, b := cat.Internal[i], cat.Internal[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		if a.RouteName != b.RouteName {
			return a.RouteName < b.RouteName
		}
		return a.Path < b.Path
	})

	sort.Slice(cat.Unannotated, func(i, j int) bool {
		a, b := cat.Unannotated[i], cat.Unannotated[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		if a.Method != b.Method {
			return a.Method < b.Method
		}
		return a.Path < b.Path
	})

	// Index workflows by ID and links by WorkflowID.
	byID := make(map[string]*Spec, len(cat.Workflows))
	for i := range cat.Workflows {
		w := &cat.Workflows[i]
		if w.ID != "" {
			if _, exists := byID[w.ID]; !exists {
				byID[w.ID] = w
			}
		}
	}

	// Attach multi-view workflow parts to their parent workflow and run parity
	// checks using the parent workflow's roles.
	for _, part := range scannedParts {
		parent, ok := byID[part.spec.PartOf]
		if !ok {
			continue
		}
		parent.Endpoints = append(parent.Endpoints, Endpoint{
			Method:      part.spec.Method,
			Path:        part.spec.Path,
			RouteName:   part.spec.RouteName,
			Symbol:      part.spec.Symbol,
			File:        part.spec.File,
			Line:        part.spec.Line,
			HandlerFile: part.handlerFile,
			HandlerLine: part.handlerLine,
			Step:        part.spec.Step,
		})
		hasPublic := slices.Contains(parent.Roles, "public")
		if part.dr != nil {
			checkRouteNoStore(part.sp, part.dr, parent.ID, hasPublic, cat)
			checkRouteCrossOriginFormRedirect(part.sp, part.dr, parent.ID, cat)
		} else if part.fn != nil {
			if part.fn.isHTTPHandler && !hasPublic && !strings.HasPrefix(part.spec.Path, "/api/") && !part.fn.isJSONOnly && !packageFuncHasNoStore(part.sp, part.fn) {
				cat.Anomalies = append(cat.Anomalies, Anomaly{
					Code:       CodeMissingNoStore,
					File:       part.fn.file,
					Line:       part.fn.line,
					WorkflowID: parent.ID,
					Symbol:     part.spec.Symbol,
					Method:     part.spec.Method,
					Path:       part.spec.Path,
					Message:    fmt.Sprintf("authenticated HTML handler %s does not set Cache-Control: no-store", part.spec.Symbol),
					FixHint:    `Set w.Header().Set("Cache-Control", "no-store") in authenticated HTML handlers (or use views.NewResource).`,
				})
			}
			if part.fn.isHTTPHandler && strings.EqualFold(part.spec.Method, "POST") && len(part.fn.crossOriginRedirects) > 0 && !packageFuncHasFormActionHelper(part.sp, part.fn) {
				for _, hit := range part.fn.crossOriginRedirects {
					cat.Anomalies = append(cat.Anomalies, makeCrossOriginFormRedirectAnomaly(
						part.fn.file, hit.line, parent.ID, part.spec.Symbol, part.spec.Method, part.spec.Path, hit.target,
					))
				}
			}
		}
	}
	for i := range cat.Workflows {
		eps := cat.Workflows[i].Endpoints
		if len(eps) > 1 {
			sort.Slice(eps, func(a, b int) bool {
				if eps[a].File != eps[b].File {
					return eps[a].File < eps[b].File
				}
				if eps[a].Line != eps[b].Line {
					return eps[a].Line < eps[b].Line
				}
				if eps[a].Method != eps[b].Method {
					return eps[a].Method < eps[b].Method
				}
				if eps[a].Path != eps[b].Path {
					return eps[a].Path < eps[b].Path
				}
				if eps[a].Symbol != eps[b].Symbol {
					return eps[a].Symbol < eps[b].Symbol
				}
				return eps[a].Step < eps[b].Step
			})
		}
	}

	sort.Slice(cat.Anomalies, func(i, j int) bool {
		a, b := cat.Anomalies[i], cat.Anomalies[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		if a.Code != b.Code {
			return a.Code < b.Code
		}
		return a.WorkflowID < b.WorkflowID
	})
	linksByID := make(map[string][]E2ELink)
	for _, l := range cat.E2ELinks {
		linksByID[l.WorkflowID] = append(linksByID[l.WorkflowID], l)
	}

	roleSet := map[string]bool{}
	modSet := map[string]bool{}

	for i := range cat.Workflows {
		w := &cat.Workflows[i]

		// Resolve handoff roles.
		for j := range w.Handoffs {
			h := &w.Handoffs[j]
			if h.FromRole == "" && len(w.Roles) > 0 {
				h.FromRole = w.Roles[0]
			}
			if h.ToRole == "" && h.ToWorkflowID != "" {
				if target, ok := byID[h.ToWorkflowID]; ok && len(target.Roles) > 0 {
					h.ToRole = target.Roles[0]
				}
			}
		}

		// Attach E2E links and classify coverage.
		links := linksByID[w.ID]
		if len(links) > 0 {
			w.E2ETests = append([]E2ELink(nil), links...)
		}
		w.E2ECoverage = classifyCoverage(links)

		for _, r := range w.Roles {
			if r != "" {
				roleSet[r] = true
			}
		}
		if w.Module != "" {
			modSet[w.Module] = true
		}
	}

	cat.Roles = sortedKeys(roleSet)
	cat.Modules = sortedKeys(modSet)
}

func classifyCoverage(links []E2ELink) string {
	if len(links) == 0 {
		return CoverageNone
	}
	for _, l := range links {
		if l.Kind == E2EKindBrowser || l.Kind == E2EKindComment {
			return CoverageFull
		}
	}
	return CoveragePartial
}

func dedupeAndSortE2ELinks(links []E2ELink) []E2ELink {
	if len(links) == 0 {
		return nil
	}
	type key struct {
		id, test, file string
		line           int
		kind           string
	}
	seen := make(map[key]int, len(links))
	out := make([]E2ELink, 0, len(links))
	for _, l := range links {
		k := key{l.WorkflowID, l.TestName, l.File, l.Line, l.Kind}
		if idx, exists := seen[k]; exists {
			if l.HasMutationInteraction {
				out[idx].HasMutationInteraction = true
			}
			continue
		}
		seen[k] = len(out)
		out = append(out, l)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.WorkflowID != b.WorkflowID {
			return a.WorkflowID < b.WorkflowID
		}
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		if a.TestName != b.TestName {
			return a.TestName < b.TestName
		}
		return a.Kind < b.Kind
	})
	return out
}

func callSelector(fun ast.Expr) *ast.SelectorExpr {
	switch f := fun.(type) {
	case *ast.SelectorExpr:
		return f
	case *ast.IndexExpr:
		return callSelector(f.X)
	case *ast.IndexListExpr:
		return callSelector(f.X)
	}
	return nil
}

func isAlias(expr ast.Expr, alias, fallback string) bool {
	id, ok := expr.(*ast.Ident)
	if !ok {
		return false
	}
	return id.Name == alias || id.Name == fallback
}

func isNilIdent(expr ast.Expr) bool {
	id, ok := expr.(*ast.Ident)
	return ok && id.Name == "nil"
}

func joinURLPrefix(prefix, path string) string {
	if prefix == "" {
		return path
	}
	return strings.TrimSuffix(prefix, "/") + path
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func sortedKeys(m map[string]bool) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func cloneMap[K comparable, V any](src map[K]V) map[K]V {
	dst := make(map[K]V, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

// Package uic implements deterministic Cicadel component compilation using templ's
// parser/IR and generator. It is a build dependency, not a runtime renderer.
package uic

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"go/ast"
	"go/format"
	goparser "go/parser"
	"go/token"
	"path"
	"strconv"
	"strings"

	"github.com/a-h/parse"
	"github.com/a-h/templ/generator"
	parser "github.com/a-h/templ/parser/v2"
	"github.com/a-h/templ/parser/v2/visitor"
	"github.com/cicadalabsmv/cicadel/internal/svgpolicy"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
)

const Version = "templ-v0.3.1100/cicadel-3"

// Compile has no filesystem, clock, or request dependencies. The same relative
// path and bytes produce identical Go bytes. No regex/template rewriting occurs.
func Compile(file string, source []byte) ([]byte, error) {
	return compileMarkup(file, source, nil)
}

func compileMarkup(file string, source []byte, tsx *tsxOutput) ([]byte, error) {
	markup := string(source)
	if tsx != nil {
		markup = tsx.markup
	}
	tree, err := parser.ParseString(markup)
	if err != nil {
		d := &ui.Diagnostic{Code: "UI_PARSE", File: file, Message: err.Error()}
		var pe parse.ParseError
		if errors.As(err, &pe) {
			d.Line = pe.Pos.Line + 1
			d.Column = pe.Pos.Col + 1
		}
		return nil, d
	}
	diag := func(r parser.Range, msg string) error {
		return &ui.Diagnostic{Code: "UI_SYNTAX", File: file, Line: int(r.From.Line) + 1, Column: int(r.From.Col) + 1, Message: msg}
	}
	v := visitor.New()
	key := func(k parser.AttributeKey, r parser.Range, expression bool) error {
		constant, ok := k.(parser.ConstantAttributeKey)
		if !ok {
			return diag(r, "dynamic attribute names are unsupported; use ui.Merge")
		}
		name := strings.ToLower(constant.Name)
		if name == "style" && !expression {
			return diag(r, "static style attributes are unsupported; use a class, or style={ ui.Style(...) } for computed values")
		}
		if strings.HasPrefix(name, "on") || name == "srcdoc" {
			return diag(r, "event handlers and srcdoc attributes are unsupported")
		}
		return nil
	}
	v.ConstantAttribute = func(n *parser.ConstantAttribute) error { return key(n.Key, n.Range, false) }
	v.ExpressionAttribute = func(n *parser.ExpressionAttribute) error { return key(n.Key, n.Range, true) }
	v.BoolExpressionAttribute = func(n *parser.BoolExpressionAttribute) error { return key(n.Key, n.Range, false) }
	v.BoolConstantAttribute = func(n *parser.BoolConstantAttribute) error { return key(n.Key, n.Range, false) }
	originalElement := v.Element
	v.Element = func(n *parser.Element) error {
		switch strings.ToLower(n.Name) {
		case "svg":
			if err := checkSVG(n, diag); err != nil {
				return err
			}
		case "script", "style", "math", "iframe", "object", "embed", "xmp", "plaintext", "noembed", "noframes", "noscript":
			return diag(n.Range, "foreign/embedded active content is unsupported; use ui.Script, ui.JSONData or ui.Embed")
		}

		if strings.EqualFold(n.Name, "title") || strings.EqualFold(n.Name, "textarea") {
			for _, child := range n.Children {
				switch child.(type) {
				case *parser.Text, *parser.StringExpression, *parser.Whitespace:
				default:
					return diag(n.Range, "title/textarea accept text expressions only, not HTML components")
				}
			}
		}
		return originalElement(n)
	}
	v.ChildrenExpression = func(n *parser.ChildrenExpression) error {
		return diag(n.Range, "use an explicit ui.Content Children slot")
	}
	v.ScriptElement = func(n *parser.ScriptElement) error {
		return diag(n.Range, "script elements are unsupported; serve external enhancement resources explicitly")
	}
	v.RawElement = func(n *parser.RawElement) error { return diag(n.Range, "raw/style elements are unsupported") }
	v.ScriptTemplate = func(n *parser.ScriptTemplate) error { return diag(n.Range, "script templates are unsupported") }
	v.CSSTemplate = func(n *parser.CSSTemplate) error {
		return diag(n.Range, "CSS templates are unsupported; use a static stylesheet")
	}
	if err = tree.Visit(v); err != nil {
		return nil, err
	}
	var output bytes.Buffer
	if _, err = generator.Generate(tree, &output, generator.WithFileName(file), generator.WithVersion(Version)); err != nil {
		return nil, &ui.Diagnostic{Code: "UI_GENERATE", File: file, Message: err.Error()}
	}
	// Instrument the generated Go AST, not text substitutions. Every markup body
	// receives a frame, even a recursive call to a private generated function.
	fset := token.NewFileSet()
	goFile, err := goparser.ParseFile(fset, file, output.Bytes(), goparser.ParseComments)
	if err != nil {
		return nil, err
	}
	positions := map[string]parser.Range{}
	for _, node := range tree.Nodes {
		if t, ok := node.(*parser.HTMLTemplate); ok {
			name := strings.SplitN(t.Expression.Value, "(", 2)[0]
			pos := t.Range
			if tsx != nil {
				pos.From.Line = uint32(tsx.line - 1)
				pos.From.Col = uint32(tsx.column - 1)
			}
			positions[strings.TrimSpace(name)] = pos
		}
	}
	if len(positions) > 0 {
		imp := &ast.GenDecl{Tok: token.IMPORT, Specs: []ast.Spec{&ast.ImportSpec{Name: ast.NewIdent("cicadelui"), Path: &ast.BasicLit{Kind: token.STRING, Value: strconv.Quote("github.com/cicadalabsmv/cicadel/pkg/ui")}}}}
		goFile.Decls = append([]ast.Decl{imp}, goFile.Decls...)
		for _, decl := range goFile.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			pos, ok := positions[fn.Name.Name]
			if !ok {
				continue
			}
			for _, stmt := range fn.Body.List {
				ret, ok := stmt.(*ast.ReturnStmt)
				if !ok || len(ret.Results) != 1 {
					continue
				}
				lit := func(s string) ast.Expr { return &ast.BasicLit{Kind: token.STRING, Value: strconv.Quote(s)} }
				number := func(n uint32) ast.Expr { return &ast.BasicLit{Kind: token.INT, Value: fmt.Sprint(n + 1)} }
				ret.Results[0] = &ast.CallExpr{Fun: &ast.SelectorExpr{X: ast.NewIdent("cicadelui"), Sel: ast.NewIdent("Frame")}, Args: []ast.Expr{lit(tree.Package.Expression.Value + "." + fn.Name.Name), lit(file), number(pos.From.Line), number(pos.From.Col), ret.Results[0]}}
			}
		}
	}
	// Generated literal writes must never consult upstream TEMPL_DEV_MODE or a
	// runtime source filesystem. Redirect them structurally to our literal writer.
	// Also strip dead `ctx = templ.ClearChildren(ctx)` statements because Cicadel
	// forbids { children... } at compile time (avoiding a context.WithValue per call).
	ast.Inspect(goFile, func(node ast.Node) bool {
		if block, ok := node.(*ast.BlockStmt); ok {
			filtered := block.List[:0]
			for _, stmt := range block.List {
				if isClearChildrenAssign(stmt) {
					continue
				}
				filtered = append(filtered, stmt)
			}
			block.List = filtered
			return true
		}
		if assign, ok := node.(*ast.AssignStmt); ok {
			rewriteExpression(assign)
		}
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "WriteString" {
			return true
		}
		id, ok := sel.X.(*ast.Ident)
		if ok && id.Name == "templruntime" {
			sel.X = ast.NewIdent("cicadelui")
			sel.Sel = ast.NewIdent("WriteLiteral")
		}
		return true
	})
	// The upstream CLI normally runs goimports; deduplicate explicit templ imports
	// structurally without a formatting tool changing source-map positions.
	seenImports := map[string]bool{}
	var decls []ast.Decl
	for _, decl := range goFile.Decls {
		g, ok := decl.(*ast.GenDecl)
		if !ok || g.Tok != token.IMPORT {
			decls = append(decls, decl)
			continue
		}
		var specs []ast.Spec
		for _, spec := range g.Specs {
			im := spec.(*ast.ImportSpec)
			key := im.Path.Value
			alias := path.Base(strings.Trim(im.Path.Value, `"`))
			if im.Name != nil {
				alias = im.Name.Name
			}
			key += "/" + alias
			if !seenImports[key] {
				specs = append(specs, spec)
				seenImports[key] = true
			}
		}
		g.Specs = specs
		if len(specs) > 0 {
			decls = append(decls, g)
		}
	}
	goFile.Decls = decls
	// Single-pass formatting: emit the source SHA256 comment directly before
	// format.Node so we avoid re-parsing and re-formatting with format.Source.
	// Hash includes source even when it changes only comments/whitespace.
	output.Reset()
	fmt.Fprintf(&output, "// Cicadel source SHA256: %x\n", sha256.Sum256(source))
	if err = format.Node(&output, fset, goFile); err != nil {
		return nil, err
	}
	return bytes.Clone(output.Bytes()), nil
}

// Only rewrite the generator's value, error assignments. In particular, leave
// calls in user Go expressions and context-specific attribute resolvers alone.
func rewriteExpression(assign *ast.AssignStmt) {
	if assign.Tok != token.ASSIGN || len(assign.Lhs) != 2 || len(assign.Rhs) != 1 {
		return
	}
	errID, ok := assign.Lhs[1].(*ast.Ident)
	if !ok || !strings.HasPrefix(errID.Name, "templ_") || !strings.HasSuffix(errID.Name, "_Err") {
		return
	}
	call, ok := assign.Rhs[0].(*ast.CallExpr)
	if !ok {
		return
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return
	}
	switch sel.Sel.Name {
	case "JoinStringErrs":
		if id, ok := sel.X.(*ast.Ident); ok && id.Name == "templ" {
			sel.X = ast.NewIdent("cicadelui")
		}
	case "Resolve":
		ctor, ok := sel.X.(*ast.CallExpr)
		if !ok {
			return
		}
		fn, ok := ctor.Fun.(*ast.SelectorExpr)
		if !ok || fn.Sel.Name != "NewAttributeExpression" {
			return
		}
		if id, ok := fn.X.(*ast.Ident); ok && id.Name == "templruntime" {
			fn.X = ast.NewIdent("cicadelui")
		}
	}
}

func isClearChildrenAssign(stmt ast.Stmt) bool {
	assign, ok := stmt.(*ast.AssignStmt)
	if !ok || assign.Tok != token.ASSIGN || len(assign.Lhs) != 1 || len(assign.Rhs) != 1 {
		return false
	}
	lhs, ok := assign.Lhs[0].(*ast.Ident)
	if !ok || lhs.Name != "ctx" {
		return false
	}
	call, ok := assign.Rhs[0].(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "ClearChildren" {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok || pkg.Name != "templ" {
		return false
	}
	arg, ok := call.Args[0].(*ast.Ident)
	return ok && arg.Name == "ctx"
}

// checkSVG admits inline vector drawing: allowlisted SVG elements and
// attributes, text, text expressions and control flow. Component calls,
// spread attributes, links, foreign content, scripts and styles are rejected.
func checkSVG(root *parser.Element, diag func(parser.Range, string) error) error {
	var nodes func(element string, children []parser.Node) error
	var attrs func(element string, list []parser.Attribute) error
	attrs = func(element string, list []parser.Attribute) error {
		for _, a := range list {
			var k parser.AttributeKey
			var r parser.Range
			literal, isLiteral := "", false
			switch a := a.(type) {
			case *parser.ConstantAttribute:
				k, r, literal, isLiteral = a.Key, a.Range, a.Value, true
			case *parser.BoolConstantAttribute:
				k, r = a.Key, a.Range
			case *parser.ExpressionAttribute:
				k, r = a.Key, a.Range
			case *parser.BoolExpressionAttribute:
				k, r = a.Key, a.Range
			case *parser.ConditionalAttribute:
				if err := attrs(element, a.Then); err != nil {
					return err
				}
				if err := attrs(element, a.Else); err != nil {
					return err
				}
				continue
			default:
				return diag(root.Range, "svg elements accept explicit attributes only, not spread attributes")
			}
			constant, ok := k.(parser.ConstantAttributeKey)
			if !ok {
				return diag(r, "dynamic attribute names are unsupported; use ui.Merge")
			}
			name := constant.Name
			if svgpolicy.Reference(name) {
				if !isLiteral || !svgpolicy.Value(element, name, literal) {
					return diag(r, "svg href must be a literal same-document reference (#id) on a use element")
				}
				continue
			}
			if !svgpolicy.Attribute(name) {
				return diag(r, "svg attribute "+name+" is unsupported")
			}
			if isLiteral && !svgpolicy.Value(element, name, literal) {
				return diag(r, "svg attribute "+name+" may only reference the document (url(#id))")
			}
			if strings.HasPrefix(strings.ToLower(name), "xmlns") && !isLiteral {
				return diag(r, "svg namespaces must be literal")
			}
		}
		return nil
	}
	nodes = func(element string, children []parser.Node) error {
		for _, child := range children {
			switch c := child.(type) {
			case *parser.Element:
				if !svgpolicy.Element(c.Name) {
					return diag(c.Range, "svg element "+c.Name+" is unsupported; inline svg allows static vector drawing only")
				}
				if err := attrs(c.Name, c.Attributes); err != nil {
					return err
				}
				if err := nodes(c.Name, c.Children); err != nil {
					return err
				}
			case *parser.Text, *parser.Whitespace, *parser.StringExpression, *parser.GoComment, *parser.HTMLComment:
			case *parser.IfExpression:
				if err := nodes(element, c.Then); err != nil {
					return err
				}
				for _, e := range c.ElseIfs {
					if err := nodes(element, e.Then); err != nil {
						return err
					}
				}
				if err := nodes(element, c.Else); err != nil {
					return err
				}
			case *parser.ForExpression:
				if err := nodes(element, c.Children); err != nil {
					return err
				}
			case *parser.SwitchExpression:
				for _, cs := range c.Cases {
					if err := nodes(element, cs.Children); err != nil {
						return err
					}
				}
			default:
				return diag(root.Range, "svg accepts SVG elements, text and control flow only, not component calls or raw content")
			}
		}
		return nil
	}
	if err := attrs(root.Name, root.Attributes); err != nil {
		return err
	}
	return nodes(root.Name, root.Children)
}

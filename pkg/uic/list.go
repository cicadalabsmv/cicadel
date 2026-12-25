package uic

import (
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/constant"
	"go/types"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/cicadalabsmv/cicadel/internal/tailwind"
	"golang.org/x/tools/go/packages"
)

// ComponentField describes an exported field on a component's Props struct.
type ComponentField struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

// ComponentInfo describes an exported ui.Definition[P, S] component contract.
type ComponentInfo struct {
	Name    string           `json:"name"`
	Symbol  string           `json:"symbol"`
	Package string           `json:"package"`
	File    string           `json:"file"`
	Line    int              `json:"line"`
	Source  string           `json:"source,omitempty"`
	Props   []ComponentField `json:"props"`
	Slots   []string         `json:"slots"`
}

// List statically inspects exported ui.Definition[P, S] values in the Go
// module at root and in any packages listed in ui.css.json.
func List(ctx context.Context, root string) ([]ComponentInfo, error) {
	if root == "" {
		root = "."
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}

	patterns := []string{"./..."}
	extraPkgs, err := configuredCSSPackages(absRoot)
	if err != nil {
		return nil, err
	}
	extraSet := make(map[string]bool, len(extraPkgs))
	for _, pkg := range extraPkgs {
		if pkg == "" || extraSet[pkg] {
			continue
		}
		extraSet[pkg] = true
		patterns = append(patterns, pkg)
	}

	cfg := &packages.Config{
		Context: ctx,
		Dir:     absRoot,
		Mode: packages.NeedName |
			packages.NeedFiles |
			packages.NeedSyntax |
			packages.NeedTypes |
			packages.NeedTypesInfo |
			packages.NeedModule,
	}
	pkgs, err := packages.Load(cfg, patterns...)
	if err != nil {
		return nil, err
	}

	seenPkgs := make(map[string]bool, len(pkgs))
	results := []ComponentInfo{}
	for _, pkg := range pkgs {
		if pkg == nil || seenPkgs[pkg.PkgPath] {
			continue
		}
		seenPkgs[pkg.PkgPath] = true
		if pkg.Types == nil {
			if extraSet[pkg.PkgPath] && len(pkg.Errors) > 0 {
				return nil, fmt.Errorf("ui list %s: %s", pkg.PkgPath, pkg.Errors[0].Msg)
			}
			continue
		}
		scope := pkg.Types.Scope()
		for _, name := range scope.Names() {
			obj, ok := scope.Lookup(name).(*types.Var)
			if !ok || !obj.Exported() {
				continue
			}
			propsType, slotsType, isDef := definitionTypeArgs(obj.Type())
			if !isDef {
				continue
			}
			compName, compSource := extractDefinitionMeta(pkg, obj)
			if compName == "" {
				compName = obj.Name()
			}
			file := ""
			line := 0
			if pkg.Fset != nil && obj.Pos().IsValid() {
				pos := pkg.Fset.Position(obj.Pos())
				file = formatComponentFile(absRoot, pos.Filename)
				line = pos.Line
			}
			slotFields := structFields(slotsType, pkg.Types)
			slots := make([]string, 0, len(slotFields))
			for _, sf := range slotFields {
				slots = append(slots, sf.Name)
			}
			results = append(results, ComponentInfo{
				Name:    compName,
				Symbol:  obj.Name(),
				Package: pkg.PkgPath,
				File:    file,
				Line:    line,
				Source:  compSource,
				Props:   structFields(propsType, pkg.Types),
				Slots:   slots,
			})
		}
	}

	sort.Slice(results, func(i, j int) bool {
		if results[i].Package != results[j].Package {
			return results[i].Package < results[j].Package
		}
		if results[i].Name != results[j].Name {
			return results[i].Name < results[j].Name
		}
		return results[i].Symbol < results[j].Symbol
	})
	return results, nil
}

func configuredCSSPackages(root string) ([]string, error) {
	if !tailwind.Exists(root) {
		return nil, nil
	}
	data, err := os.ReadFile(filepath.Join(root, tailwind.ConfigFile))
	if err != nil {
		return nil, err
	}
	var cfg struct {
		Packages []string `json:"packages"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("%s: %w", tailwind.ConfigFile, err)
	}
	return cfg.Packages, nil
}

func definitionTypeArgs(t types.Type) (props, slots types.Type, ok bool) {
	t = types.Unalias(t)
	named, ok := t.(*types.Named)
	if !ok || named.Obj() == nil || named.Obj().Pkg() == nil {
		return nil, nil, false
	}
	if named.Obj().Pkg().Path() != "github.com/cicadalabsmv/cicadel/pkg/ui" || named.Obj().Name() != "Definition" {
		return nil, nil, false
	}
	args := named.TypeArgs()
	if args == nil || args.Len() != 2 {
		return nil, nil, false
	}
	return args.At(0), args.At(1), true
}

func structFields(t types.Type, currentPkg *types.Package) []ComponentField {
	t = types.Unalias(t)
	if ptr, ok := t.(*types.Pointer); ok {
		t = types.Unalias(ptr.Elem())
	}
	st, ok := t.Underlying().(*types.Struct)
	if !ok {
		return []ComponentField{}
	}
	qual := func(other *types.Package) string {
		if other == nil || other == currentPkg {
			return ""
		}
		return other.Name()
	}
	fields := make([]ComponentField, 0, st.NumFields())
	for i := range st.NumFields() {
		f := st.Field(i)
		if !f.Exported() {
			continue
		}
		fields = append(fields, ComponentField{
			Name: f.Name(),
			Type: types.TypeString(f.Type(), qual),
		})
	}
	return fields
}

func extractDefinitionMeta(pkg *packages.Package, target *types.Var) (name, source string) {
	if pkg.TypesInfo == nil {
		return "", ""
	}
	for _, file := range pkg.Syntax {
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, spec := range gen.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for idx, ident := range vs.Names {
					if pkg.TypesInfo.Defs[ident] != target {
						continue
					}
					if idx >= len(vs.Values) {
						return "", ""
					}
					lit, ok := vs.Values[idx].(*ast.CompositeLit)
					if !ok {
						return "", ""
					}
					for _, elt := range lit.Elts {
						kv, ok := elt.(*ast.KeyValueExpr)
						if !ok {
							continue
						}
						key, ok := kv.Key.(*ast.Ident)
						if !ok {
							continue
						}
						val := evalStringExpr(pkg.TypesInfo, kv.Value)
						switch key.Name {
						case "Name":
							name = val
						case "Source":
							source = val
						}
					}
					return name, source
				}
			}
		}
	}
	return "", ""
}

func evalStringExpr(info *types.Info, expr ast.Expr) string {
	if tv, ok := info.Types[expr]; ok && tv.Value != nil && tv.Value.Kind() == constant.String {
		return constant.StringVal(tv.Value)
	}
	if lit, ok := expr.(*ast.BasicLit); ok {
		if s, err := strconv.Unquote(lit.Value); err == nil {
			return s
		}
	}
	return ""
}

func formatComponentFile(absRoot, filename string) string {
	if filename == "" {
		return ""
	}
	rel, err := filepath.Rel(absRoot, filename)
	if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return filepath.ToSlash(rel)
	}
	return filepath.ToSlash(filename)
}

func writeComponentList(out io.Writer, components []ComponentInfo, jsonOutput bool) error {
	if jsonOutput {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(components)
	}
	if len(components) == 0 {
		_, err := fmt.Fprintln(out, "No exported ui.Definition components found.")
		return err
	}
	for _, c := range components {
		loc := c.File
		if c.Line > 0 {
			loc = fmt.Sprintf("%s:%d", loc, c.Line)
		}
		if _, err := fmt.Fprintf(out, "%s (%s) [%s.%s]\n", c.Name, loc, c.Package, c.Symbol); err != nil {
			return err
		}
		if len(c.Props) > 0 {
			parts := make([]string, len(c.Props))
			for i, p := range c.Props {
				parts[i] = p.Name + " " + p.Type
			}
			if _, err := fmt.Fprintf(out, "  props: %s\n", strings.Join(parts, ", ")); err != nil {
				return err
			}
		}
		if len(c.Slots) > 0 {
			if _, err := fmt.Fprintf(out, "  slots: %s\n", strings.Join(c.Slots, ", ")); err != nil {
				return err
			}
		}
	}
	return nil
}

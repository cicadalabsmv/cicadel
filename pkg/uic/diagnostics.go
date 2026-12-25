package uic

import (
	"github.com/cicadalabsmv/cicadel/pkg/ui"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var goErrorLine = regexp.MustCompile(`^(.+\.go):([0-9]+):([0-9]+): (.+)$`)

// GoDiagnostics preserves the exact generated position in the message and maps
// it to its owning source component declaration for source-oriented navigation.
// Parser errors and expression render errors have more precise source positions.
func GoDiagnostics(output string) []*ui.Diagnostic {
	return GoDiagnosticsIn(".", output)
}

// GoDiagnosticsIn is GoDiagnostics resolving relative _templ.go paths under root.
func GoDiagnosticsIn(root, output string) []*ui.Diagnostic {
	var result []*ui.Diagnostic
	for _, line := range strings.Split(output, "\n") {
		match := goErrorLine.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		ln, _ := strconv.Atoi(match[2])
		col, _ := strconv.Atoi(match[3])
		d := &ui.Diagnostic{Code: "UI_TYPE", File: match[1], Line: ln, Column: col, Message: match[4]}
		if strings.HasSuffix(d.File, "_templ.go") {
			target := d.File
			if root != "" && root != "." && !filepath.IsAbs(target) {
				target = filepath.Join(root, target)
			}
			data, err := os.ReadFile(target)
			if err == nil {
				fs := token.NewFileSet()
				file, err := parser.ParseFile(fs, d.File, data, 0)
				if err == nil {
					for _, decl := range file.Decls {
						fn, ok := decl.(*ast.FuncDecl)
						if !ok || fs.Position(fn.Pos()).Line > ln || fs.Position(fn.End()).Line < ln {
							continue
						}
						ast.Inspect(fn, func(n ast.Node) bool {
							call, ok := n.(*ast.CallExpr)
							if !ok {
								return true
							}
							sel, ok := call.Fun.(*ast.SelectorExpr)
							if !ok || sel.Sel.Name != "Frame" || len(call.Args) != 5 {
								return true
							}
							id, ok := sel.X.(*ast.Ident)
							if !ok || id.Name != "cicadelui" {
								return true
							}
							f, fok := call.Args[1].(*ast.BasicLit)
							l, lok := call.Args[2].(*ast.BasicLit)
							c, cok := call.Args[3].(*ast.BasicLit)
							if fok && lok && cok {
								source, e := strconv.Unquote(f.Value)
								if e == nil {
									d.Message += " (generated " + line + ")"
									d.File = filepath.ToSlash(source)
									if strings.HasSuffix(source, ".tsx") {
										d.FixHint = "Check the component props and slots against the generated Go contract."
									}
									d.Line, _ = strconv.Atoi(l.Value)
									d.Column, _ = strconv.Atoi(c.Value)
								}
							}
							return false
						})
					}
				}
			}
		}
		result = append(result, d)
	}
	return result
}

package codegen

import (
	"bytes"
	"fmt"
	"go/parser"
	"os"
	"path/filepath"
	"strings"
)

// PropSpec describes one typed prop field for GenerateComponent.
type PropSpec struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

// ComponentOptions configures codegen.GenerateComponent.
type ComponentOptions struct {
	ProjectRoot string
	Target      string // "<app>:<Name>"
	TSX         bool   // Author a server TSX component.
	PropsSpec   string
	SlotsSpec   string
	Props       []PropSpec
	Slots       []string
	Kind        string // card, table, form, modal, page, default
	DryRun      bool
	Force       bool
}

// ParsePropsSpec parses a comma-separated list of "Name:type" prop declarations.
func ParsePropsSpec(raw string) ([]PropSpec, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	seen := map[string]bool{}
	var props []PropSpec
	for part := range strings.SplitSeq(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		name, typ, ok := strings.Cut(part, ":")
		if !ok {
			return nil, fmt.Errorf("codegen: prop %q must have the form Name:type", part)
		}
		name = strings.TrimSpace(name)
		typ = strings.TrimSpace(typ)
		if !isExportedIdent(name) {
			return nil, fmt.Errorf("codegen: prop name %q must be an exported PascalCase Go identifier", name)
		}
		if typ == "" {
			return nil, fmt.Errorf("codegen: prop %q requires a Go type", name)
		}
		if _, err := parser.ParseExpr(typ); err != nil {
			return nil, fmt.Errorf("codegen: prop %q has invalid Go type %q: %w", name, typ, err)
		}
		if seen[name] {
			return nil, fmt.Errorf("codegen: duplicate prop %q", name)
		}
		seen[name] = true
		props = append(props, PropSpec{Name: name, Type: typ})
	}
	return props, nil
}

// ParseSlotsSpec parses a comma-separated list of PascalCase slot names.
func ParseSlotsSpec(raw string) ([]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	seen := map[string]bool{}
	var slots []string
	for part := range strings.SplitSeq(raw, ",") {
		name := strings.TrimSpace(part)
		if name == "" {
			continue
		}
		if !isExportedIdent(name) {
			return nil, fmt.Errorf("codegen: slot name %q must be an exported PascalCase Go identifier", name)
		}
		if !seen[name] {
			seen[name] = true
			slots = append(slots, name)
		}
	}
	return slots, nil
}

// GenerateComponent generates a ui.Definition[Props, Slots] component, its
// Tailwind v4 .templ file (compiled via uic), and an escaping/render test.
func GenerateComponent(opts ComponentOptions) (GenerateReport, error) {
	if opts.ProjectRoot == "" {
		opts.ProjectRoot = "."
	}
	appName, compName, err := parseTarget(opts.Target)
	if err != nil {
		return GenerateReport{}, err
	}
	appRelDir := filepath.ToSlash(filepath.Join("apps", appName))
	appAbsDir := filepath.Join(opts.ProjectRoot, "apps", appName)
	if info, err := os.Stat(appAbsDir); err != nil || !info.IsDir() {
		return GenerateReport{}, fmt.Errorf("codegen: app directory %s not found", appRelDir)
	}

	kind := strings.ToLower(strings.TrimSpace(opts.Kind))
	if kind == "" {
		kind = "default"
	}
	switch kind {
	case "default", "card", "table", "form", "modal", "page":
	default:
		return GenerateReport{}, fmt.Errorf("codegen: unknown component kind %q (want default, card, table, form, modal, or page)", opts.Kind)
	}

	props := append([]PropSpec(nil), opts.Props...)
	if opts.PropsSpec != "" {
		parsed, err := ParsePropsSpec(opts.PropsSpec)
		if err != nil {
			return GenerateReport{}, err
		}
		props = append(props, parsed...)
	}
	if len(props) == 0 {
		props = []PropSpec{{Name: "Title", Type: "string"}}
	}

	slots := append([]string(nil), opts.Slots...)
	if opts.SlotsSpec != "" {
		parsed, err := ParseSlotsSpec(opts.SlotsSpec)
		if err != nil {
			return GenerateReport{}, err
		}
		slots = append(slots, parsed...)
	}

	snake := toSnakeCase(compName)
	camel := toCamelCase(compName)

	if opts.TSX {
		return generateTSX(opts, appName, compName, kind, props, slots)
	}
	goBytes := renderComponentGo(appName, compName, snake, camel, appRelDir, props, slots)
	templBytes := renderComponentTempl(appName, compName, camel, kind, props, slots)
	testBytes := renderComponentTest(appName, compName, props, slots, false)

	goRel := filepath.ToSlash(filepath.Join(appRelDir, "components_"+snake+".go"))
	templRel := filepath.ToSlash(filepath.Join(appRelDir, "components_"+snake+".templ"))
	testRel := filepath.ToSlash(filepath.Join(appRelDir, "components_"+snake+"_test.go"))

	planned := []plannedFile{
		{relPath: goRel, role: "component", content: goBytes},
		{relPath: templRel, role: "template", content: templBytes, isTempl: true},
		{relPath: testRel, role: "test", content: testBytes},
	}
	actions, notes, err := applyPlannedFiles(opts.ProjectRoot, planned, opts.DryRun, opts.Force)
	if err != nil {
		return GenerateReport{}, err
	}

	return GenerateReport{
		Generator: "component",
		Target:    fmt.Sprintf("%s:%s", appName, compName),
		DryRun:    opts.DryRun,
		Files:     actions,
		NextCommands: []string{
			"go tool cicadel ui build",
			"go tool cicadel ui check --json",
			fmt.Sprintf("go test -race -run Test%s ./apps/%s", compName, appName),
		},
		EditGuide: []EditHint{
			{
				File:        goRel,
				Section:     "Defaults / Validate",
				Instruction: fmt.Sprintf("Extend %s.Defaults and %s.Validate with domain invariants (without mutating caller slices/maps).", compName, compName),
			},
			{
				File:        templRel,
				Section:     camel + "Body",
				Instruction: "Refine Tailwind v4 utility classes and slot markup, then run `go tool cicadel ui build`.",
			},
		},
		Notes: notes,
	}, nil
}

func renderComponentGo(pkg, compName, snake, camel, appRelDir string, props []PropSpec, slots []string) []byte {
	var b bytes.Buffer
	needsTime := false
	needsFields := false
	for _, p := range props {
		if strings.Contains(p.Type, "time.Time") {
			needsTime = true
		}
		if strings.Contains(p.Type, "fields.") {
			needsFields = true
		}
	}

	fmt.Fprintf(&b, "package %s\n\n", pkg)
	b.WriteString("import (\n")
	if needsTime {
		b.WriteString("\t\"time\"\n\n")
	}
	if needsFields {
		b.WriteString("\t\"github.com/cicadalabsmv/cicadel/pkg/fields\"\n")
	}
	b.WriteString("\t\"github.com/cicadalabsmv/cicadel/pkg/ui\"\n")
	b.WriteString(")\n\n")

	fmt.Fprintf(&b, "// %sProps configures %s.\n", compName, compName)
	fmt.Fprintf(&b, "type %sProps struct {\n", compName)
	for _, p := range props {
		fmt.Fprintf(&b, "\t%s %s\n", p.Name, p.Type)
	}
	b.WriteString("}\n\n")

	slotsType := "ui.NoSlots"
	if len(slots) > 0 {
		slotsType = compName + "Slots"
		fmt.Fprintf(&b, "// %s defines explicit content slots for %s.\n", slotsType, compName)
		fmt.Fprintf(&b, "type %s struct {\n", slotsType)
		for _, s := range slots {
			fmt.Fprintf(&b, "\t%s ui.Content\n", s)
		}
		b.WriteString("}\n\n")
	}

	requiredProp := ""
	for _, p := range props {
		if p.Type == "string" && (p.Name == "Title" || p.Name == "Label") {
			requiredProp = p.Name
			break
		}
	}
	hasChildrenSlot := false
	for _, s := range slots {
		if s == "Children" {
			hasChildrenSlot = true
			break
		}
	}

	fmt.Fprintf(&b, "// %s is a typed Cicadel UI component.\n", compName)
	fmt.Fprintf(&b, "var %s = ui.Definition[%sProps, %s]{\n", compName, compName, slotsType)
	fmt.Fprintf(&b, "\tName:   %q,\n", pkg+":"+snake)
	fmt.Fprintf(&b, "\tSource: %q,\n", appRelDir+"/components_"+snake+".templ")
	fmt.Fprintf(&b, "\tDefaults: func(p %sProps) %sProps {\n", compName, compName)
	b.WriteString("\t\t// TODO(codegen): apply default values without mutating caller slices or maps.\n")
	b.WriteString("\t\treturn p\n")
	b.WriteString("\t},\n")
	fmt.Fprintf(&b, "\tValidate: func(p %sProps, s %s) error {\n", compName, slotsType)
	if requiredProp != "" {
		fmt.Fprintf(&b, "\t\tif err := ui.Required(%q, p.%s); err != nil {\n\t\t\treturn err\n\t\t}\n", requiredProp, requiredProp)
	}
	if hasChildrenSlot {
		b.WriteString("\t\tif s.Children.Empty() {\n\t\t\treturn ui.Required(\"Children slot\", \"\")\n\t\t}\n")
	}
	if requiredProp == "" {
		b.WriteString("\t\t_ = p\n")
	}
	if !hasChildrenSlot {
		b.WriteString("\t\t_ = s\n")
	}
	b.WriteString("\t\treturn nil\n")
	b.WriteString("\t},\n")
	fmt.Fprintf(&b, "\tBody: %sBody,\n", camel)
	b.WriteString("}\n")
	return b.Bytes()
}

func renderComponentTempl(pkg, compName, camel, kind string, props []PropSpec, slots []string) []byte {
	var body bytes.Buffer
	needsFmt := false
	needsStrconv := false

	slotsType := "ui.NoSlots"
	slotArg := "_"
	if len(slots) > 0 {
		slotsType = compName + "Slots"
		slotArg = "s"
	}

	writePropValue := func(indent string, p PropSpec) {
		switch p.Type {
		case "string":
			fmt.Fprintf(&body, "%s<span>{ p.%s }</span>\n", indent, p.Name)
		case "bool":
			fmt.Fprintf(&body, "%sif p.%s {\n", indent, p.Name)
			fmt.Fprintf(&body, "%s\t<span class=\"inline-flex items-center rounded-full bg-brand/10 px-2.5 py-0.5 text-xs font-medium text-brand\">%s</span>\n", indent, toTitleLabel(p.Name))
			fmt.Fprintf(&body, "%s}\n", indent)
		case "int":
			needsStrconv = true
			fmt.Fprintf(&body, "%s<span>{ strconv.Itoa(p.%s) }</span>\n", indent, p.Name)
		case "int64":
			needsStrconv = true
			fmt.Fprintf(&body, "%s<span>{ strconv.FormatInt(p.%s, 10) }</span>\n", indent, p.Name)
		default:
			needsFmt = true
			fmt.Fprintf(&body, "%s<span>{ fmt.Sprintf(\"%%v\", p.%s) }</span>\n", indent, p.Name)
		}
	}

	writeSlot := func(indent, name string) {
		fmt.Fprintf(&body, "%sif !s.%s.Empty() {\n", indent, name)
		fmt.Fprintf(&body, "%s\t<div>@s.%s</div>\n", indent, name)
		fmt.Fprintf(&body, "%s}\n", indent)
	}

	fmt.Fprintf(&body, "templ %sBody(p %sProps, %s %s) {\n", camel, compName, slotArg, slotsType)
	switch kind {
	case "card":
		body.WriteString("\t<section class=\"overflow-hidden rounded-card border border-border bg-surface p-5 shadow-xs space-y-3\">\n")
	case "table":
		body.WriteString("\t<div class=\"overflow-x-auto rounded-card border border-border bg-surface shadow-xs\">\n")
		body.WriteString("\t\t<table class=\"min-w-full divide-y divide-border text-start text-sm\">\n")
		body.WriteString("\t\t\t<thead class=\"bg-surface-muted/70 text-xs font-semibold uppercase tracking-wide text-ink-muted\">\n\t\t\t\t<tr>\n")
		for _, p := range props {
			fmt.Fprintf(&body, "\t\t\t\t\t<th scope=\"col\" class=\"px-4 py-3 text-start\">%s</th>\n", toTitleLabel(p.Name))
		}
		body.WriteString("\t\t\t\t</tr>\n\t\t\t</thead>\n\t\t\t<tbody class=\"divide-y divide-border bg-surface text-ink\">\n\t\t\t\t<tr>\n")
		for _, p := range props {
			body.WriteString("\t\t\t\t\t<td class=\"px-4 py-3\">\n")
			writePropValue("\t\t\t\t\t\t", p)
			body.WriteString("\t\t\t\t\t</td>\n")
		}
		body.WriteString("\t\t\t\t</tr>\n\t\t\t</tbody>\n\t\t</table>\n")
		for _, s := range slots {
			writeSlot("\t\t", s)
		}
		body.WriteString("\t</div>\n}\n")
		goto finalize
	case "form":
		body.WriteString("\t<div class=\"rounded-card border border-border bg-surface p-5 shadow-xs space-y-4\">\n")
	case "modal":
		body.WriteString("\t<details class=\"relative inline-block\">\n")
		body.WriteString("\t\t<summary class=\"inline-flex items-center rounded-lg border border-border bg-surface px-3 py-1.5 text-sm font-medium text-ink hover:bg-surface-muted cursor-pointer list-none\">Details</summary>\n")
		body.WriteString("\t\t<div class=\"mt-2 w-80 rounded-card border border-border bg-surface p-4 shadow-lg space-y-3\">\n")
	case "page":
		body.WriteString("\t<div class=\"mx-auto max-w-5xl px-4 py-8 sm:px-6 lg:px-8 space-y-6\">\n")
	default:
		body.WriteString("\t<div class=\"rounded-card border border-border bg-surface p-4 text-sm text-ink space-y-2\">\n")
	}

	if len(props) > 0 {
		body.WriteString("\t\t<div class=\"space-y-1\">\n")
		for i, p := range props {
			if i == 0 && p.Type == "string" {
				fmt.Fprintf(&body, "\t\t\t<h3 class=\"text-base font-semibold text-ink\">{ p.%s }</h3>\n", p.Name)
				continue
			}
			body.WriteString("\t\t\t<div class=\"flex items-center gap-2 text-sm text-ink-muted\">\n")
			fmt.Fprintf(&body, "\t\t\t\t<span class=\"font-medium text-ink\">%s:</span>\n", toTitleLabel(p.Name))
			writePropValue("\t\t\t\t", p)
			body.WriteString("\t\t\t</div>\n")
		}
		body.WriteString("\t\t</div>\n")
	}
	for _, s := range slots {
		writeSlot("\t\t", s)
	}
	switch kind {
	case "card":
		body.WriteString("\t</section>\n")
	case "modal":
		body.WriteString("\t\t</div>\n\t</details>\n")
	default:
		body.WriteString("\t</div>\n")
	}
	body.WriteString("}\n")

finalize:
	var out bytes.Buffer
	fmt.Fprintf(&out, "package %s\n\n", pkg)
	if needsFmt || needsStrconv || len(slots) == 0 {
		out.WriteString("import (\n")
		if needsFmt {
			out.WriteString("\t\"fmt\"\n")
		}
		if needsStrconv {
			out.WriteString("\t\"strconv\"\n")
		}
		if len(slots) == 0 {
			out.WriteString("\t\"github.com/cicadalabsmv/cicadel/pkg/ui\"\n")
		}
		out.WriteString(")\n\n")
	}
	out.Write(body.Bytes())
	return out.Bytes()
}

func renderComponentTest(pkg, compName string, props []PropSpec, slots []string, tsx bool) []byte {
	hasText := len(slots) > 0
	for _, p := range props {
		if p.Type == "string" {
			hasText = true
		}
	}
	var b bytes.Buffer
	fmt.Fprintf(&b, "package %s\n\n", pkg)
	b.WriteString("import (\n")
	b.WriteString("\t\"strings\"\n")
	b.WriteString("\t\"testing\"\n\n")
	b.WriteString("\t\"github.com/cicadalabsmv/cicadel/pkg/ui\"\n")
	b.WriteString(")\n\n")

	fmt.Fprintf(&b, "func Test%sRenderAndEscaping(t *testing.T) {\n", compName)
	b.WriteString("\tt.Parallel()\n")
	if hasText {
		b.WriteString("\tpayload := `<script>alert(\"xss\")</script>`\n")
	}
	fmt.Fprintf(&b, "\tprops := %sProps{\n", compName)
	for _, p := range props {
		switch p.Type {
		case "string":
			fmt.Fprintf(&b, "\t\t%s: \"Sample \" + payload,\n", p.Name)
		case "bool", "boolean":
			fmt.Fprintf(&b, "\t\t%s: true,\n", p.Name)
		case "int", "int64", "int32", "uint", "uint64", "float64", "float32", "number":
			fmt.Fprintf(&b, "\t\t%s: 42,\n", p.Name)
		}
	}
	b.WriteString("\t}\n")

	if len(slots) > 0 || tsx {
		fmt.Fprintf(&b, "\tslots := %sSlots{\n", compName)
		for _, s := range slots {
			fmt.Fprintf(&b, "\t\t%s: ui.Text(\"Slot \" + payload),\n", s)
		}
		b.WriteString("\t}\n")
	} else {
		b.WriteString("\tslots := ui.NoSlots{}\n")
	}

	fmt.Fprintf(&b, "\tout, err := (ui.Renderer{}).Render(t.Context(), %s.Call(props, slots))\n", compName)
	fmt.Fprintf(&b, "\tif err != nil {\n\t\tt.Fatalf(\"render %s: %%v\", err)\n\t}\n", compName)
	b.WriteString("\thtmlOut := string(out)\n")
	b.WriteString("\tif strings.Contains(htmlOut, \"<script>\") {\n")
	b.WriteString("\t\tt.Fatalf(\"unescaped script payload in output:\\n%s\", htmlOut)\n")
	b.WriteString("\t}\n")
	if hasText {
		b.WriteString("\tif !strings.Contains(htmlOut, \"&lt;script&gt;\") {\n")
		b.WriteString("\t\tt.Fatalf(\"expected escaped payload in output:\\n%s\", htmlOut)\n")
		b.WriteString("\t}\n")

	} else {
		b.WriteString("\tif htmlOut == \"\" { t.Fatal(\"empty component\") }\n")
	}
	// Also verify validation failure if Title/Label or Children slot exists
	hasRequiredCheck := false
	for _, p := range props {
		if p.Type == "string" && (p.Name == "Title" || p.Name == "Label") {
			hasRequiredCheck = true
			break
		}
	}
	for _, s := range slots {
		if s == "Children" {
			hasRequiredCheck = true
			break
		}
	}
	if hasRequiredCheck {
		if len(slots) > 0 || tsx {
			fmt.Fprintf(&b, "\tif _, err := (ui.Renderer{}).Render(t.Context(), %s.Call(%sProps{}, %sSlots{})); err == nil {\n", compName, compName, compName)
		} else {
			fmt.Fprintf(&b, "\tif _, err := (ui.Renderer{}).Render(t.Context(), %s.Call(%sProps{}, ui.NoSlots{})); err == nil {\n", compName, compName)
		}
		b.WriteString("\t\tt.Fatal(\"expected validation error on empty required prop/slot\")\n")
		b.WriteString("\t}\n")
	}

	b.WriteString("}\n")
	return b.Bytes()
}

func generateTSX(opts ComponentOptions, app, name, kind string, props []PropSpec, slots []string) (GenerateReport, error) {
	var fields, body strings.Builder
	tag := map[string]string{"default": "div", "page": "main", "card": "section", "table": "table", "form": "form", "modal": "details"}[kind]

	for _, prop := range props {
		if !isExportedIdent(prop.Name) {
			return GenerateReport{}, fmt.Errorf("codegen: invalid prop %q", prop.Name)
		}
		typ := map[string]string{"string": "string", "bool": "boolean", "float64": "number", "number": "number", "boolean": "boolean"}[prop.Type]
		if typ == "" {
			return GenerateReport{}, fmt.Errorf("codegen: unsupported TSX prop %s, use string, boolean or number", prop.Type)
		}
		key := strings.ToLower(prop.Name[:1]) + prop.Name[1:]
		fmt.Fprintf(&fields, "  %s: %s;\n", key, typ)
		fmt.Fprintf(&body, "      <span>{props.%s}</span>\n", key)

	}
	for _, slot := range slots {
		if !isExportedIdent(slot) {
			return GenerateReport{}, fmt.Errorf("codegen: invalid slot %q", slot)
		}
		key := strings.ToLower(slot[:1]) + slot[1:]
		fmt.Fprintf(&fields, "  %s: ReactNode;\n", key)
		fmt.Fprintf(&body, "      {props.%s}\n", key)
	}
	content := body.String()
	if kind == "table" {
		content = "<tbody><tr><td>\n" + content + "      </td></tr></tbody>\n"
	}
	var source strings.Builder
	if len(slots) > 0 {
		source.WriteString("import type { ReactNode } from \"react\";\n\n")
	}
	fmt.Fprintf(&source, `export interface %sProps {
%s}

export function %s(props: %sProps) {
  return (
    <%s className="rounded-lg border p-4">
%s    </%s>
  );
}
`, name, fields.String(), name, name, tag, content, tag)
	base := "apps/" + app + "/components_" + toSnakeCase(name)
	test := renderComponentTest(app, name, props, slots, true)
	actions, notes, err := applyPlannedFiles(opts.ProjectRoot, []plannedFile{
		{relPath: base + ".tsx", content: []byte(source.String()), role: "component", isTempl: true},
		{relPath: base + "_test.go", content: test, role: "test"},
	}, opts.DryRun, opts.Force)
	if err != nil {
		return GenerateReport{}, err
	}
	return GenerateReport{Generator: "component", Target: opts.Target, DryRun: opts.DryRun, Files: actions, Notes: notes,
		NextCommands: []string{"go tool cicadel ui build", "go tool cicadel ui check --json", "go test ./apps/" + app},
		EditGuide:    []EditHint{{File: base + ".tsx", Section: name, Instruction: "Edit the typed props and JSX, then rebuild."}}}, nil
}

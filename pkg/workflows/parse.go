package workflows

import (
	"go/ast"
	"go/token"
	"strconv"
	"strings"
)

type parsedToken struct {
	key    string
	value  string
	hasKey bool
}

// ParseCommentGroup parses structured cicadel:workflow, cicadel:workflow-part,
// cicadel:workflow-internal, cicadel:ears, cicadel:accept, cicadel:deny, and
// cicadel:handoff directives from a Go comment group. It returns (spec, true)
// if a workflow, part, or internal directive was found.
func ParseCommentGroup(cg *ast.CommentGroup) (Spec, bool) {
	if cg == nil || len(cg.List) == 0 {
		return Spec{}, false
	}
	lines := make([]string, 0, len(cg.List))
	for _, c := range cg.List {
		text := c.Text
		if strings.HasPrefix(text, "//") {
			lines = append(lines, strings.TrimSpace(strings.TrimPrefix(text, "//")))
			continue
		}
		if strings.HasPrefix(text, "/*") && strings.HasSuffix(text, "*/") {
			body := strings.TrimSuffix(strings.TrimPrefix(text, "/*"), "*/")
			for _, line := range strings.Split(body, "\n") {
				lines = append(lines, strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "*")))
			}
		}
	}
	return ParseDocLines(lines)
}

// ParseDocComment parses structured cicadel workflow directives from a plain
// comment string (such as ast.CommentGroup.Text()).
func ParseDocComment(text string) (Spec, bool) {
	rawLines := strings.Split(text, "\n")
	lines := make([]string, 0, len(rawLines))
	for _, l := range rawLines {
		l = strings.TrimSpace(l)
		l = strings.TrimSpace(strings.TrimPrefix(l, "//"))
		lines = append(lines, l)
	}
	return ParseDocLines(lines)
}

// ParseDocLines parses structured cicadel workflow directives from cleaned
// comment lines.
func ParseDocLines(lines []string) (Spec, bool) {
	var spec Spec
	found := false
	collectingStory := false
	var storyParts []string

	flushStory := func() {
		if len(storyParts) > 0 && spec.Story == "" {
			spec.Story = strings.Join(storyParts, " ")
		}
		storyParts = nil
		collectingStory = false
	}

	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" {
			if collectingStory {
				flushStory()
			}
			continue
		}

		if rest, ok := cutDirective(line, "cicadel:workflow-internal"); ok {
			flushStory()
			found = true
			spec.Internal = true
			tokens := tokenizeDirective(rest)
			var positional []string
			for _, tok := range tokens {
				if tok.hasKey {
					switch strings.ToLower(tok.key) {
					case "reason":
						spec.InternalReason = tok.value
					case "route":
						applyRouteSpec(&spec, tok.value)
					case "module":
						spec.Module = tok.value
					}
				} else {
					positional = append(positional, tok.value)
				}
			}
			if spec.InternalReason == "" && len(positional) > 0 {
				spec.InternalReason = strings.Join(positional, " ")
			}
			continue
		}

		if rest, ok := cutDirective(line, "cicadel:workflow-part"); ok {
			flushStory()
			found = true
			spec.ID = ""
			tokens := tokenizeDirective(rest)
			var positional []string
			for _, tok := range tokens {
				if !tok.hasKey {
					positional = append(positional, tok.value)
					continue
				}
				switch strings.ToLower(tok.key) {
				case "id", "workflow", "part_of", "target":
					spec.PartOf = tok.value
				case "step", "desc", "description":
					spec.Step = tok.value
				case "route":
					applyRouteSpec(&spec, tok.value)
				case "module":
					spec.Module = tok.value
				}
			}
			if spec.PartOf == "" && len(positional) > 0 {
				spec.PartOf = positional[0]
				positional = positional[1:]
			}
			if spec.Step == "" && len(positional) > 0 {
				spec.Step = strings.Join(positional, " ")
			}
			continue
		}

		if rest, ok := cutDirective(line, "cicadel:workflow"); ok {
			flushStory()
			found = true
			tokens := tokenizeDirective(rest)
			for _, tok := range tokens {
				if !tok.hasKey {
					if spec.ID == "" {
						spec.ID = tok.value
					}
					continue
				}
				switch strings.ToLower(tok.key) {
				case "id":
					spec.ID = tok.value
				case "role", "roles":
					for _, part := range strings.Split(tok.value, ",") {
						role := strings.TrimSpace(part)
						if role != "" {
							spec.Roles = append(spec.Roles, role)
						}
					}
				case "cadence":
					spec.Cadence = tok.value
				case "title":
					spec.Title = tok.value
				case "desc", "description":
					spec.Description = tok.value
				case "story":
					spec.Story = tok.value
				case "route":
					applyRouteSpec(&spec, tok.value)
				case "module":
					spec.Module = tok.value
				case "auth":
					spec.AuthSummary = tok.value
				}
			}
			if spec.Story == "" {
				collectingStory = true
			}
			continue
		}

		if rest, ok := cutDirective(line, "cicadel:ears"); ok {
			flushStory()
			if stmt, hasStmt := parseDirectiveSentence(rest); hasStmt {
				spec.AcceptanceCriteria = append(spec.AcceptanceCriteria, stmt)
			}
			continue
		}

		if rest, ok := cutDirective(line, "cicadel:accept"); ok {
			flushStory()
			if stmt, hasStmt := parseDirectiveSentence(rest); hasStmt {
				spec.AcceptanceCriteria = append(spec.AcceptanceCriteria, stmt)
			}
			continue
		}

		if rest, ok := cutDirective(line, "cicadel:deny"); ok {
			flushStory()
			tokens := tokenizeDirective(rest)
			for _, tok := range tokens {
				if tok.hasKey {
					spec.NegativeBoundaries = append(spec.NegativeBoundaries, tok.key+": "+tok.value)
				} else if tok.value != "" {
					spec.NegativeBoundaries = append(spec.NegativeBoundaries, tok.value)
				}
			}
			continue
		}

		if rest, ok := cutDirective(line, "cicadel:handoff"); ok {
			flushStory()
			tokens := tokenizeDirective(rest)
			var h Handoff
			var positional []string
			for _, tok := range tokens {
				if tok.hasKey {
					switch strings.ToLower(tok.key) {
					case "from", "from_role":
						h.FromRole = tok.value
					case "to", "to_role":
						h.ToRole = tok.value
					case "id", "target", "workflow":
						h.ToWorkflowID = tok.value
					case "desc", "description":
						h.Description = tok.value
					}
				} else {
					positional = append(positional, tok.value)
				}
			}
			if h.ToWorkflowID == "" && len(positional) > 0 {
				h.ToWorkflowID = positional[0]
				positional = positional[1:]
			}
			if h.Description == "" && len(positional) > 0 {
				h.Description = strings.Join(positional, " ")
			}
			if h.ToWorkflowID != "" {
				spec.Handoffs = append(spec.Handoffs, h)
			}
			continue
		}

		if strings.HasPrefix(line, "cicadel:") {
			flushStory()
			continue
		}

		if collectingStory {
			storyParts = append(storyParts, line)
		}
	}

	flushStory()
	return spec, found
}

// ParseE2EComments extracts workflow IDs from `// cicadel:e2e <ID>...` comment
// lines in a comment group, returning the workflow IDs with their source lines.
func ParseE2EComments(fset *token.FileSet, cg *ast.CommentGroup) []struct {
	WorkflowID string
	Line       int
} {
	if cg == nil {
		return nil
	}
	var out []struct {
		WorkflowID string
		Line       int
	}
	for _, c := range cg.List {
		baseLine := fset.Position(c.Pos()).Line
		rawLines := []string{c.Text}
		if strings.HasPrefix(c.Text, "/*") {
			body := strings.TrimSuffix(strings.TrimPrefix(c.Text, "/*"), "*/")
			rawLines = strings.Split(body, "\n")
		}
		for i, raw := range rawLines {
			line := strings.TrimSpace(raw)
			line = strings.TrimSpace(strings.TrimPrefix(line, "//"))
			line = strings.TrimSpace(strings.TrimPrefix(line, "*"))
			rest, ok := cutDirective(line, "cicadel:e2e")
			if !ok {
				continue
			}
			for _, tok := range tokenizeDirective(rest) {
				val := tok.value
				if tok.hasKey {
					if strings.EqualFold(tok.key, "id") || strings.EqualFold(tok.key, "workflow") {
						val = tok.value
					} else {
						continue
					}
				}
				for _, part := range strings.Split(val, ",") {
					id := strings.TrimSpace(part)
					if id != "" {
						out = append(out, struct {
							WorkflowID string
							Line       int
						}{WorkflowID: id, Line: baseLine + i})
					}
				}
			}
		}
	}
	return out
}

func cutDirective(line, name string) (string, bool) {
	if !strings.HasPrefix(line, name) {
		return "", false
	}
	rest := line[len(name):]
	if rest == "" {
		return "", true
	}
	if rest[0] == ' ' || rest[0] == '\t' {
		return strings.TrimSpace(rest), true
	}
	return "", false
}

// parseDirectiveSentence extracts a single sentence argument from a directive
// such as cicadel:ears or cicadel:accept. If the entire value is enclosed in a
// single pair of quotes, it is unquoted; otherwise the trimmed sentence is
// preserved verbatim (including any inline quotes or backticks).
func parseDirectiveSentence(rest string) (string, bool) {
	trimmed := strings.TrimSpace(rest)
	if trimmed == "" {
		return "", false
	}
	if len(trimmed) >= 2 && trimmed[0] == '"' && trimmed[len(trimmed)-1] == '"' {
		if unquoted, err := strconv.Unquote(trimmed); err == nil {
			return strings.TrimSpace(unquoted), true
		}
	}
	if len(trimmed) >= 2 && trimmed[0] == '\'' && trimmed[len(trimmed)-1] == '\'' && !strings.Contains(trimmed[1:len(trimmed)-1], "'") {
		return strings.TrimSpace(trimmed[1 : len(trimmed)-1]), true
	}
	return trimmed, true
}

func applyRouteSpec(spec *Spec, raw string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return
	}
	fields := strings.Fields(raw)
	if len(fields) >= 2 {
		spec.Method = strings.ToUpper(fields[0])
		spec.Path = fields[1]
		return
	}
	spec.Path = fields[0]
}

// tokenizeDirective parses space-separated tokens supporting key="quoted value",
// key='quoted value', key=bare, and bare or quoted positional arguments.
func tokenizeDirective(input string) []parsedToken {
	var tokens []parsedToken
	i := 0
	n := len(input)

	skipSpaces := func() {
		for i < n && (input[i] == ' ' || input[i] == '\t') {
			i++
		}
	}

	readQuoted := func(quote byte) string {
		i++ // consume opening quote
		var b strings.Builder
		for i < n {
			ch := input[i]
			if ch == '\\' && i+1 < n {
				i++
				b.WriteByte(input[i])
				i++
				continue
			}
			if ch == quote {
				i++ // consume closing quote
				break
			}
			b.WriteByte(ch)
			i++
		}
		return b.String()
	}

	for {
		skipSpaces()
		if i >= n {
			break
		}
		if input[i] == '"' || input[i] == '\'' {
			val := readQuoted(input[i])
			tokens = append(tokens, parsedToken{value: val})
			continue
		}
		start := i
		eqPos := -1
		for i < n && input[i] != ' ' && input[i] != '\t' {
			if input[i] == '=' && eqPos < 0 {
				eqPos = i
				i++
				if i < n && (input[i] == '"' || input[i] == '\'') {
					key := input[start:eqPos]
					val := readQuoted(input[i])
					tokens = append(tokens, parsedToken{key: key, value: val, hasKey: true})
					start = -1
					break
				}
				continue
			}
			i++
		}
		if start < 0 {
			continue
		}
		raw := input[start:i]
		if eqPos > start {
			key := input[start:eqPos]
			val := input[eqPos+1 : i]
			tokens = append(tokens, parsedToken{key: key, value: val, hasKey: true})
		} else {
			tokens = append(tokens, parsedToken{value: raw})
		}
	}
	return tokens
}

// extractSpecFromExpr statically extracts a workflows.Spec literal or
// workflows.PartSpec(...) call from expr (supporting workflows.Spec{...},
// &workflows.Spec{...}, workflows.PartSpec(...), or package-level variable
// references resolved via specVars).
func extractSpecFromExpr(expr ast.Expr, consts map[string]string, specVars map[string]Spec) (Spec, bool) {
	if expr == nil {
		return Spec{}, false
	}
	switch e := expr.(type) {
	case *ast.ParenExpr:
		return extractSpecFromExpr(e.X, consts, specVars)
	case *ast.UnaryExpr:
		if e.Op == token.AND {
			return extractSpecFromExpr(e.X, consts, specVars)
		}
	case *ast.Ident:
		if sp, ok := specVars[e.Name]; ok {
			return sp.Clone(), true
		}
	case *ast.CompositeLit:
		return extractSpecFromCompositeLit(e, consts)
	case *ast.CallExpr:
		if sp, ok := extractPartSpecFromCall(e, "", consts); ok {
			return sp, true
		}
	}
	return Spec{}, false
}

func extractPartSpecFromCall(call *ast.CallExpr, workflowsAlias string, consts map[string]string) (Spec, bool) {
	if call == nil || len(call.Args) == 0 {
		return Spec{}, false
	}
	matched := false
	if sel := callSelector(call.Fun); sel != nil && sel.Sel.Name == "PartSpec" {
		if workflowsAlias == "" {
			matched = true
		} else if isAlias(sel.X, workflowsAlias, "workflows") {
			matched = true
		}
	} else if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "PartSpec" {
		matched = true
	}
	if !matched {
		return Spec{}, false
	}
	id, ok := evalStringExpr(call.Args[0], consts)
	if !ok {
		return Spec{}, false
	}
	var steps []string
	for _, arg := range call.Args[1:] {
		if s, ok := evalStringExpr(arg, consts); ok {
			steps = append(steps, s)
		}
	}
	return PartSpec(id, steps...), true
}

func extractSpecFromCompositeLit(lit *ast.CompositeLit, consts map[string]string) (Spec, bool) {
	if lit == nil {
		return Spec{}, false
	}
	var spec Spec
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		keyIdent, ok := kv.Key.(*ast.Ident)
		if !ok {
			continue
		}
		switch keyIdent.Name {
		case "ID":
			if s, ok := evalStringExpr(kv.Value, consts); ok {
				spec.ID = s
			}
		case "PartOf":
			if s, ok := evalStringExpr(kv.Value, consts); ok {
				spec.PartOf = s
			}
		case "Step":
			if s, ok := evalStringExpr(kv.Value, consts); ok {
				spec.Step = s
			}
		case "Roles":
			spec.Roles = evalStringSliceExpr(kv.Value, consts)
		case "Title":
			if s, ok := evalStringExpr(kv.Value, consts); ok {
				spec.Title = s
			}
		case "Description":
			if s, ok := evalStringExpr(kv.Value, consts); ok {
				spec.Description = s
			}
		case "Story":
			if s, ok := evalStringExpr(kv.Value, consts); ok {
				spec.Story = s
			}
		case "AcceptanceCriteria":
			spec.AcceptanceCriteria = evalStringSliceExpr(kv.Value, consts)
		case "Cadence":
			if s, ok := evalStringExpr(kv.Value, consts); ok {
				spec.Cadence = s
			}
		case "Module":
			if s, ok := evalStringExpr(kv.Value, consts); ok {
				spec.Module = s
			}
		case "Method":
			if s, ok := evalStringExpr(kv.Value, consts); ok {
				spec.Method = s
			}
		case "Path":
			if s, ok := evalStringExpr(kv.Value, consts); ok {
				spec.Path = s
			}
		case "RouteName":
			if s, ok := evalStringExpr(kv.Value, consts); ok {
				spec.RouteName = s
			}
		case "Symbol":
			if s, ok := evalStringExpr(kv.Value, consts); ok {
				spec.Symbol = s
			}
		case "AuthSummary":
			if s, ok := evalStringExpr(kv.Value, consts); ok {
				spec.AuthSummary = s
			}
		case "NegativeBoundaries":
			spec.NegativeBoundaries = evalStringSliceExpr(kv.Value, consts)
		case "Handoffs":
			spec.Handoffs = evalHandoffsExpr(kv.Value, consts)
		case "Internal":
			if b, ok := evalBoolExpr(kv.Value); ok {
				spec.Internal = b
			}
		case "InternalReason":
			if s, ok := evalStringExpr(kv.Value, consts); ok {
				spec.InternalReason = s
			}
		}
	}
	return spec, true
}

func evalHandoffsExpr(expr ast.Expr, consts map[string]string) []Handoff {
	lit, ok := expr.(*ast.CompositeLit)
	if !ok {
		return nil
	}
	var out []Handoff
	for _, elt := range lit.Elts {
		itemLit, ok := elt.(*ast.CompositeLit)
		if !ok {
			continue
		}
		var h Handoff
		for _, field := range itemLit.Elts {
			kv, ok := field.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			ident, ok := kv.Key.(*ast.Ident)
			if !ok {
				continue
			}
			val, ok := evalStringExpr(kv.Value, consts)
			if !ok {
				continue
			}
			switch ident.Name {
			case "FromRole":
				h.FromRole = val
			case "ToRole":
				h.ToRole = val
			case "ToWorkflowID":
				h.ToWorkflowID = val
			case "Description":
				h.Description = val
			}
		}
		if h.ToWorkflowID != "" || h.Description != "" {
			out = append(out, h)
		}
	}
	return out
}

func evalStringSliceExpr(expr ast.Expr, consts map[string]string) []string {
	lit, ok := expr.(*ast.CompositeLit)
	if !ok {
		return nil
	}
	var out []string
	for _, elt := range lit.Elts {
		if s, ok := evalStringExpr(elt, consts); ok {
			out = append(out, s)
		}
	}
	return out
}

func evalStringExpr(expr ast.Expr, consts map[string]string) (string, bool) {
	if expr == nil {
		return "", false
	}
	switch e := expr.(type) {
	case *ast.ParenExpr:
		return evalStringExpr(e.X, consts)
	case *ast.BasicLit:
		if e.Kind == token.STRING {
			s, err := strconv.Unquote(e.Value)
			if err == nil {
				return s, true
			}
		}
	case *ast.Ident:
		if v, ok := consts[e.Name]; ok {
			return v, true
		}
	case *ast.SelectorExpr:
		if x, ok := e.X.(*ast.Ident); ok && x.Name == "http" {
			if m, ok := httpMethodConst(e.Sel.Name); ok {
				return m, true
			}
		}
	case *ast.BinaryExpr:
		if e.Op == token.ADD {
			l, okL := evalStringExpr(e.X, consts)
			r, okR := evalStringExpr(e.Y, consts)
			if okL && okR {
				return l + r, true
			}
		}
	}
	return "", false
}

func evalBoolExpr(expr ast.Expr) (bool, bool) {
	ident, ok := expr.(*ast.Ident)
	if !ok {
		return false, false
	}
	switch ident.Name {
	case "true":
		return true, true
	case "false":
		return false, true
	default:
		return false, false
	}
}

func httpMethodConst(name string) (string, bool) {
	switch name {
	case "MethodGet":
		return "GET", true
	case "MethodHead":
		return "HEAD", true
	case "MethodPost":
		return "POST", true
	case "MethodPut":
		return "PUT", true
	case "MethodPatch":
		return "PATCH", true
	case "MethodDelete":
		return "DELETE", true
	case "MethodConnect":
		return "CONNECT", true
	case "MethodOptions":
		return "OPTIONS", true
	case "MethodTrace":
		return "TRACE", true
	default:
		return "", false
	}
}

func isWorkflowSpecType(expr ast.Expr, workflowsAlias string) bool {
	if expr == nil {
		return false
	}
	switch t := expr.(type) {
	case *ast.StarExpr:
		return isWorkflowSpecType(t.X, workflowsAlias)
	case *ast.SelectorExpr:
		if id, ok := t.X.(*ast.Ident); ok && t.Sel.Name == "Spec" {
			return id.Name == "workflows" || (workflowsAlias != "" && id.Name == workflowsAlias)
		}
	case *ast.Ident:
		return t.Name == "Spec"
	}
	return false
}

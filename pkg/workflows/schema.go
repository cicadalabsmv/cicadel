package workflows

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// Schema versions enforced in YAML frontmatter for generated workflow Markdown
// documents under agentdocs/workflows/.
const (
	SchemaVersionRole  = "cicadel.workflows.v1"
	SchemaVersionIndex = "cicadel.workflows.index.v1"
)

var (
	roleHeadingPattern      = regexp.MustCompile(`^## ([A-Z][A-Z0-9_]*-[0-9]{2,}): (.+)$`)
	numberedItemPattern     = regexp.MustCompile(`^[0-9]+\.\s+(.+)$`)
	traceabilityItemPattern = regexp.MustCompile("^\\- `(route|views|e2e)`: .+$")
	roleIndexItemPattern    = regexp.MustCompile("^\\- \\[`([a-z][a-z0-9_-]*)`\\]\\(\\./([a-z][a-z0-9_-]*)\\.md\\) — .+$")
	auditItemPattern        = regexp.MustCompile("^\\- `(uncovered|anomaly)`: .+$")
)

// DocSchemaError describes a single strict-schema violation inside a workflow
// Markdown file under agentdocs/workflows/.
type DocSchemaError struct {
	Line    int    `json:"line,omitempty"`
	Message string `json:"message"`
}

// ValidateWorkflowMarkdown validates a workflow catalog Markdown file
// ({role}.md or README.md) against Cicadel's strict, zero-fluff YAML
// frontmatter + EARS Markdown schema.
func ValidateWorkflowMarkdown(filename string, content []byte) []DocSchemaError {
	base := filepath.Base(strings.TrimSpace(filename))
	isIndex := strings.EqualFold(base, "README.md")

	normalized := strings.ReplaceAll(string(content), "\r\n", "\n")
	lines := strings.Split(normalized, "\n")

	var errs []DocSchemaError
	addErr := func(line int, msg string) {
		errs = append(errs, DocSchemaError{Line: line, Message: msg})
	}

	if len(lines) == 0 || lines[0] != "---" {
		addErr(1, `workflow doc must start on line 1 with YAML frontmatter delimiter "---"`)
		return errs
	}

	fmEnd := -1
	for i := 1; i < len(lines); i++ {
		if lines[i] == "---" {
			fmEnd = i
			break
		}
	}
	if fmEnd < 0 {
		addErr(1, `unterminated YAML frontmatter (missing closing "---")`)
		return errs
	}

	fmKeys, fmLines := parseTopLevelYAMLKeys(lines[1:fmEnd], 2)

	if isIndex {
		if got := fmKeys["schema"]; got != SchemaVersionIndex {
			line := fmLines["schema"]
			if line == 0 {
				line = 2
			}
			addErr(line, fmt.Sprintf("frontmatter schema must be %q (got %q)", SchemaVersionIndex, got))
		}
		if strings.TrimSpace(fmKeys["description"]) == "" {
			line := fmLines["description"]
			if line == 0 {
				line = 2
			}
			addErr(line, "frontmatter must declare a non-empty description")
		}
		if _, ok := fmKeys["counts"]; !ok {
			addErr(2, "frontmatter must include counts metadata")
		}
		if _, ok := fmKeys["roles"]; !ok {
			addErr(2, "frontmatter must include roles metadata")
		}
		validateIndexBody(lines[fmEnd+1:], fmEnd+2, addErr)
		return errs
	}

	// Role workflow file ({role}.md).
	if got := fmKeys["schema"]; got != SchemaVersionRole {
		line := fmLines["schema"]
		if line == 0 {
			line = 2
		}
		addErr(line, fmt.Sprintf("frontmatter schema must be %q (got %q)", SchemaVersionRole, got))
	}
	roleVal := strings.TrimSpace(fmKeys["role"])
	if roleVal == "" || !ValidRole(roleVal) {
		line := fmLines["role"]
		if line == 0 {
			line = 2
		}
		addErr(line, fmt.Sprintf("frontmatter role %q must be a lowercase slug matching ^[a-z][a-z0-9_-]*$", roleVal))
	} else if strings.HasSuffix(base, ".md") {
		fileSlug := strings.TrimSuffix(base, ".md")
		if ValidRole(fileSlug) && fileSlug != roleVal {
			addErr(fmLines["role"], fmt.Sprintf("frontmatter role %q does not match filename %q", roleVal, base))
		}
	}
	if strings.TrimSpace(fmKeys["description"]) == "" {
		line := fmLines["description"]
		if line == 0 {
			line = 2
		}
		addErr(line, "frontmatter must declare a non-empty description")
	}

	validateRoleBody(lines[fmEnd+1:], fmEnd+2, addErr)
	return errs
}

func validateRoleBody(bodyLines []string, startLine int, addErr func(int, string)) {
	const (
		stateBeforeFirstWorkflow = iota
		stateExpectUserStory
		stateInWorkflow
		stateInAcceptance
		stateInTraceability
	)

	state := stateBeforeFirstWorkflow
	workflowCount := 0
	lastHeadingLine := startLine
	seenAcceptance := false
	seenTraceability := false

	for idx, raw := range bodyLines {
		lineNum := startLine + idx
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}

		if strings.HasPrefix(trimmed, "|") {
			addErr(lineNum, "Markdown tables are not allowed in workflow docs; structured summary metadata belongs in YAML frontmatter")
			continue
		}
		if strings.HasPrefix(trimmed, "<!--") {
			addErr(lineNum, "HTML comments are not allowed in workflow docs; metadata belongs in YAML frontmatter")
			continue
		}
		if strings.HasPrefix(trimmed, "# ") {
			addErr(lineNum, `top-level "# " headings are not allowed; start workflows immediately with "## <WORKFLOW-ID>: <Title>" after frontmatter`)
			continue
		}
		if strings.HasPrefix(trimmed, "####") {
			addErr(lineNum, `unexpected heading level; only "## <WORKFLOW-ID>: <Title>", "### Acceptance Criteria", and "### Traceability" are allowed`)
			continue
		}

		if strings.HasPrefix(trimmed, "## ") {
			if state == stateExpectUserStory {
				addErr(lastHeadingLine, `workflow heading must be immediately followed by "**User Story:** As a(n) ..."`)
			}
			m := roleHeadingPattern.FindStringSubmatch(trimmed)
			if len(m) != 3 || strings.TrimSpace(m[2]) == "" {
				addErr(lineNum, fmt.Sprintf(`workflow heading %q must match "## <WORKFLOW-ID>: <Title>"`, trimmed))
			}
			workflowCount++
			lastHeadingLine = lineNum
			state = stateExpectUserStory
			seenAcceptance = false
			seenTraceability = false
			continue
		}

		if strings.HasPrefix(trimmed, "### ") {
			if state == stateBeforeFirstWorkflow {
				addErr(lineNum, `freeform section before the first "## <WORKFLOW-ID>: <Title>" heading is not allowed`)
				continue
			}
			if state == stateExpectUserStory {
				addErr(lastHeadingLine, `workflow heading must be immediately followed by "**User Story:** As a(n) ..."`)
			}
			switch trimmed {
			case "### Acceptance Criteria":
				if seenAcceptance {
					addErr(lineNum, `duplicate "### Acceptance Criteria" section in workflow`)
				}
				seenAcceptance = true
				state = stateInAcceptance
			case "### Traceability":
				if seenTraceability {
					addErr(lineNum, `duplicate "### Traceability" section in workflow`)
				}
				seenTraceability = true
				state = stateInTraceability
			default:
				addErr(lineNum, fmt.Sprintf(`unexpected section heading %q; only "### Acceptance Criteria" and "### Traceability" are allowed`, trimmed))
				state = stateInWorkflow
			}
			continue
		}

		switch state {
		case stateBeforeFirstWorkflow:
			addErr(lineNum, `freeform prose or content before the first "## <WORKFLOW-ID>: <Title>" heading is not allowed`)
		case stateExpectUserStory:
			const storyPrefix = "**User Story:**"
			if !strings.HasPrefix(trimmed, storyPrefix) {
				addErr(lineNum, `workflow heading must be immediately followed by "**User Story:** As a(n) ..."`)
				state = stateInWorkflow
				continue
			}
			story := strings.TrimSpace(strings.TrimPrefix(trimmed, storyPrefix))
			if !ValidUserStory(story) {
				addErr(lineNum, `user story must follow "As a(n) <role>, I want to <action> so that <outcome>"`)
			}
			state = stateInWorkflow
		case stateInWorkflow:
			addErr(lineNum, "freeform prose is not allowed outside structured workflow sections")
		case stateInAcceptance:
			m := numberedItemPattern.FindStringSubmatch(trimmed)
			if len(m) != 2 {
				addErr(lineNum, `lines under "### Acceptance Criteria" must be numbered EARS statements ("1. WHEN ..., THE ... SHALL ...")`)
				continue
			}
			if !ValidEARSStatement(m[1]) {
				addErr(lineNum, fmt.Sprintf("acceptance criterion %q must follow EARS syntax (WHEN/WHILE/IF...THEN/WHERE/THE <system> SHALL [NOT] <response>)", m[1]))
			}
		case stateInTraceability:
			if !traceabilityItemPattern.MatchString(trimmed) {
				addErr(lineNum, "lines under \"### Traceability\" must match \"- `route|views|e2e`: ...\"")
			}
		}
	}

	if state == stateExpectUserStory {
		addErr(lastHeadingLine, `workflow heading must be immediately followed by "**User Story:** As a(n) ..."`)
	}
	if workflowCount == 0 {
		addErr(startLine, `role workflow file must contain at least one "## <WORKFLOW-ID>: <Title>" section`)
	}
}

func validateIndexBody(bodyLines []string, startLine int, addErr func(int, string)) {
	section := ""
	seenRoles := false
	seenSections := map[string]bool{}

	for idx, raw := range bodyLines {
		lineNum := startLine + idx
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}

		if strings.HasPrefix(trimmed, "|") {
			addErr(lineNum, "Markdown tables are not allowed in workflow index docs; structured metadata belongs in YAML frontmatter")
			continue
		}
		if strings.HasPrefix(trimmed, "<!--") {
			addErr(lineNum, "HTML comments are not allowed in workflow index docs; metadata belongs in YAML frontmatter")
			continue
		}
		if strings.HasPrefix(trimmed, "# ") || strings.HasPrefix(trimmed, "###") {
			addErr(lineNum, `only "## Roles", "## Lifecycle Chains", and "## Audit" headings are allowed in README.md`)
			continue
		}

		if strings.HasPrefix(trimmed, "## ") {
			switch trimmed {
			case "## Roles":
				seenRoles = true
			case "## Lifecycle Chains", "## Audit":
			default:
				addErr(lineNum, fmt.Sprintf(`unexpected section heading %q; only "## Roles", "## Lifecycle Chains", and "## Audit" are allowed in README.md`, trimmed))
				section = "unknown"
				continue
			}
			if seenSections[trimmed] {
				addErr(lineNum, fmt.Sprintf("duplicate section heading %q in README.md", trimmed))
			}
			seenSections[trimmed] = true
			section = trimmed
			continue
		}

		switch section {
		case "":
			addErr(lineNum, `freeform prose before "## Roles" is not allowed in README.md`)
		case "## Roles":
			if trimmed == "- none" {
				continue
			}
			m := roleIndexItemPattern.FindStringSubmatch(trimmed)
			if len(m) != 3 || m[1] != m[2] {
				addErr(lineNum, "lines under \"## Roles\" must match \"- [`<role>`](./<role>.md) — ...\" or \"- none\"")
			}
		case "## Lifecycle Chains":
			if !strings.HasPrefix(trimmed, "- ") {
				addErr(lineNum, `lines under "## Lifecycle Chains" must be flat "- " bullet items`)
			}
		case "## Audit":
			if !auditItemPattern.MatchString(trimmed) {
				addErr(lineNum, "lines under \"## Audit\" must match \"- `uncovered|anomaly`: ...\"")
			}
		default:
			addErr(lineNum, "freeform prose is not allowed in README.md")
		}
	}

	if !seenRoles {
		addErr(startLine, `workflow index README.md must contain a "## Roles" section`)
	}
}

// parseTopLevelYAMLKeys extracts top-level key/value pairs and their 1-indexed
// line numbers from a YAML frontmatter block without external dependencies.
func parseTopLevelYAMLKeys(lines []string, startLine int) (map[string]string, map[string]int) {
	vals := make(map[string]string)
	lineNums := make(map[string]int)
	for i, line := range lines {
		if line == "" || strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			continue
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		key, rawVal, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		vals[key] = unquoteYAMLScalar(strings.TrimSpace(rawVal))
		lineNums[key] = startLine + i
	}
	return vals, lineNums
}

func unquoteYAMLScalar(raw string) string {
	if len(raw) >= 2 && raw[0] == '"' && raw[len(raw)-1] == '"' {
		if u, err := strconv.Unquote(raw); err == nil {
			return u
		}
	}
	if len(raw) >= 2 && raw[0] == '\'' && raw[len(raw)-1] == '\'' {
		return strings.ReplaceAll(raw[1:len(raw)-1], "''", "'")
	}
	return raw
}

// yamlScalar renders s as a valid, deterministic YAML 1.2 string scalar
// without external dependencies.
func yamlScalar(s string) string {
	if needsYAMLQuoting(s) {
		return strconv.Quote(s)
	}
	return s
}

func needsYAMLQuoting(s string) bool {
	if s == "" {
		return true
	}
	if strings.TrimSpace(s) != s {
		return true
	}
	switch strings.ToLower(s) {
	case "true", "false", "yes", "no", "on", "off", "null", "~", ".inf", "-.inf", "+.inf", ".nan":
		return true
	}
	if _, err := strconv.ParseInt(s, 0, 64); err == nil {
		return true
	}
	if _, err := strconv.ParseFloat(s, 64); err == nil {
		return true
	}
	switch s[0] {
	case '-', '?', ':', ',', '[', ']', '{', '}', '#', '&', '*', '!', '|', '>', '\'', '"', '%', '@', '`':
		return true
	}
	if strings.Contains(s, ": ") || strings.HasSuffix(s, ":") || strings.Contains(s, " #") {
		return true
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 || c == 0x7f || c == '"' || c == '\'' || c == '\\' || c == '[' || c == ']' || c == '{' || c == '}' {
			return true
		}
	}
	return false
}

func yamlInlineStringList(items []string) string {
	if len(items) == 0 {
		return "[]"
	}
	encoded := make([]string, len(items))
	for i, item := range items {
		encoded[i] = yamlScalar(item)
	}
	return "[" + strings.Join(encoded, ", ") + "]"
}

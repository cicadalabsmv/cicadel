package migrations

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

var exclusionOperator = regexp.MustCompile(`^[+*/<>=~!@#%^&|?\-]{1,16}$`)

// applyIndexAndExclusionDeclarations completes GORM's index metadata with
// PostgreSQL features that cannot be represented by a GORM tag.
func applyIndexAndExclusionDeclarations(state *State, includes map[string][]string, exclusions map[string][]ExclusionConstraint) error {
	used := map[string]bool{}
	for ti := range state.Tables {
		table := &state.Tables[ti]
		for ii := range table.Indexes {
			idx := &table.Indexes[ii]
			if cols, ok := includes[idx.Name]; ok {
				if used[idx.Name] {
					return fmt.Errorf("ambiguous index INCLUDE name %s", idx.Name)
				}
				used[idx.Name] = true
				idx.Include = append([]string(nil), cols...)
			}
		}
		if list, ok := exclusions[table.Name]; ok {
			table.Exclusions = append([]ExclusionConstraint(nil), list...)
			sort.Slice(table.Exclusions, func(i, j int) bool { return table.Exclusions[i].Name < table.Exclusions[j].Name })
		}
	}
	for name := range includes {
		if !used[name] {
			return fmt.Errorf("INCLUDE refers to unknown index %s", name)
		}
	}
	for name := range exclusions {
		found := false
		for _, table := range state.Tables {
			if table.Name == name {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("exclusions refer to unknown table %s", name)
		}
	}
	return state.validate()
}

func (e ExclusionConstraint) validate() error {
	if err := validIdentifier(e.Name); err != nil {
		return err
	}
	if e.Method != "" && e.Method != "gist" && e.Method != "spgist" && e.Method != "btree" {
		return fmt.Errorf("unsupported exclusion method %q", e.Method)
	}
	if len(e.Expressions) == 0 || len(e.Expressions) != len(e.Operators) {
		return fmt.Errorf("exclusion expressions and operators must be nonempty and parallel")
	}
	for i, expr := range e.Expressions {
		if err := validatePredicate(expr); err != nil {
			return fmt.Errorf("expression %d: %w", i, err)
		}
		if !exclusionOperator.MatchString(e.Operators[i]) || strings.Contains(e.Operators[i], "--") || strings.Contains(e.Operators[i], "/*") || strings.Contains(e.Operators[i], "*/") {
			return fmt.Errorf("unsupported exclusion operator %q", e.Operators[i])
		}
	}
	if e.Where != "" {
		if err := validatePredicate(e.Where); err != nil {
			return err
		}
	}
	return nil
}

func exclusionSQL(table string, e ExclusionConstraint) (string, string) {
	method := e.Method
	if method == "" {
		method = "gist"
	}
	parts := make([]string, len(e.Expressions))
	for i, expr := range e.Expressions {
		parts[i] = "(" + expr + ") WITH " + e.Operators[i]
	}
	up := "ALTER TABLE " + quote(table) + " ADD CONSTRAINT " + quote(e.Name) + " EXCLUDE USING " + method + " (" + strings.Join(parts, ", ") + ")"
	if e.Where != "" {
		up += " WHERE (" + e.Where + ")"
	}
	return up + ";", "ALTER TABLE " + quote(table) + " DROP CONSTRAINT " + quote(e.Name) + ";"
}

func indexMentions(i Index, column string) bool {
	if predicateMentions(i.Where, column) {
		return true
	}
	for _, c := range i.Include {
		if c == column {
			return true
		}
	}
	for _, e := range i.Expressions {
		if predicateMentions(e, column) {
			return true
		}
	}
	return false
}

func exclusionMentions(e ExclusionConstraint, column string) bool {
	if predicateMentions(e.Where, column) {
		return true
	}
	for _, expr := range e.Expressions {
		if predicateMentions(expr, column) {
			return true
		}
	}
	return false
}

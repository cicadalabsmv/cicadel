package migrations

import (
	"fmt"
	"regexp"
	"strings"

	"gorm.io/gorm/schema"
)

// indexMethods are the PostgreSQL access methods recorded in Index.Method.
// btree is the default and is recorded as an empty method.
var indexMethods = map[string]bool{"": true, "hash": true, "gin": true, "gist": true, "spgist": true, "brin": true}
var collationIdentifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,62}$`)

// indexFrom converts one GORM index declaration. Supported options:
//   - type:gin|gist|spgist|brin|hash|btree selects the access method;
//   - where:<predicate> records a partial index predicate as authored;
//   - expression:<column> <opclass> selects an operator class for that column;
//   - option:DEFERRABLE [INITIALLY DEFERRED|INITIALLY IMMEDIATE] on a
//     uniqueIndex records a deferrable UNIQUE constraint instead of an index.
func indexFrom(idx *schema.Index, columns map[string]bool) (Index, error) {
	if idx.Class != "" && idx.Class != "UNIQUE" || idx.Comment != "" {
		return Index{}, fmt.Errorf("unsupported index options for %s", idx.Name)
	}
	method := strings.ToLower(strings.TrimSpace(idx.Type))
	if method == "btree" {
		method = ""
	}
	index := Index{Name: idx.Name, Unique: idx.Class == "UNIQUE", Method: method, Where: strings.TrimSpace(idx.Where)}
	switch strings.Join(strings.Fields(strings.ToUpper(idx.Option)), " ") {
	case "":
	case "DEFERRABLE", "DEFERRABLE INITIALLY IMMEDIATE":
		index.Constraint, index.Deferrable = true, true
	case "DEFERRABLE INITIALLY DEFERRED":
		index.Constraint, index.Deferrable, index.InitiallyDeferred = true, true, true
	default:
		return Index{}, fmt.Errorf("unsupported index option %q for %s; use DEFERRABLE [INITIALLY DEFERRED]", idx.Option, idx.Name)
	}
	var opClasses, expressions, collations, sorts []string
	custom, hasExpression, hasCollation, hasSort := false, false, false, false
	for _, f := range idx.Fields {
		if f.Length != 0 {
			return Index{}, fmt.Errorf("%s: index prefix lengths are not supported", idx.Name)
		}
		if !columns[f.DBName] {
			return Index{}, fmt.Errorf("index %s refers to an unmanaged column", idx.Name)
		}
		opClass := ""
		expression := ""
		if f.Expression != "" {
			parts := strings.Fields(f.Expression)
			if len(parts) == 2 && parts[0] == f.DBName && identifier.MatchString(parts[1]) {
				opClass = strings.ToLower(parts[1])
				custom = true
			} else {
				expression = strings.TrimSpace(f.Expression)
				hasExpression = true
			}
		}
		index.Columns = append(index.Columns, f.DBName)
		opClasses = append(opClasses, opClass)
		expressions = append(expressions, expression)
		collations = append(collations, strings.TrimSpace(f.Collate))
		sorts = append(sorts, strings.ToUpper(strings.Join(strings.Fields(f.Sort), " ")))
		hasCollation = hasCollation || f.Collate != ""
		hasSort = hasSort || f.Sort != ""
	}
	if custom {
		index.OpClasses = opClasses
	}
	if hasExpression {
		index.Expressions = expressions
	}
	if hasCollation {
		index.Collations = collations
	}
	if hasSort {
		index.Sorts = sorts
	}
	if err := index.validate(); err != nil {
		return Index{}, fmt.Errorf("index %s: %w", idx.Name, err)
	}
	return index, nil
}

func (i Index) validate() error {
	if !indexMethods[i.Method] {
		return fmt.Errorf("unsupported index method %q", i.Method)
	}
	if i.Unique && i.Method != "" {
		return fmt.Errorf("unique indexes require the btree method")
	}
	if i.NullsNotDistinct && !i.Unique {
		return fmt.Errorf("NULLS NOT DISTINCT requires a unique index or constraint")
	}
	if i.Constraint && !i.Unique {
		return fmt.Errorf("constraint index must be unique")
	}
	if i.Constraint && (i.Method != "" || len(i.OpClasses) > 0 || len(i.Expressions) > 0 || len(i.Collations) > 0 || len(i.Sorts) > 0 || len(i.Include) > 0 || i.Where != "") {
		return fmt.Errorf("unique constraints cannot declare a method, operator class, expression, collation, sort, include or predicate")
	}
	if i.Deferrable && !i.Constraint {
		return fmt.Errorf("only unique constraints can be deferrable")
	}
	if i.InitiallyDeferred && !i.Deferrable {
		return fmt.Errorf("initially deferred requires deferrable")
	}
	if len(i.OpClasses) > 0 {
		if len(i.OpClasses) != len(i.Columns) {
			return fmt.Errorf("operator classes must parallel index columns")
		}
		named := false
		for _, class := range i.OpClasses {
			if class == "" {
				continue
			}
			named = true
			if err := validIdentifier(class); err != nil {
				return fmt.Errorf("operator class: %w", err)
			}
		}
		if !named {
			return fmt.Errorf("empty operator class list must be omitted")
		}
	}
	if i.Where != "" {
		if err := validatePredicate(i.Where); err != nil {
			return err
		}
	}
	for _, spec := range []struct {
		name   string
		values []string
	}{{"expressions", i.Expressions}, {"collations", i.Collations}, {"sorts", i.Sorts}} {
		if len(spec.values) > 0 && len(spec.values) != len(i.Columns) {
			return fmt.Errorf("%s must parallel index columns", spec.name)
		}
	}
	for _, expr := range i.Expressions {
		if expr != "" {
			if err := validatePredicate(expr); err != nil {
				return fmt.Errorf("index expression: %w", err)
			}
		}
	}
	for _, collation := range i.Collations {
		if collation != "" {
			if !collationIdentifier.MatchString(collation) {
				return fmt.Errorf("invalid index collation %q", collation)
			}
		}
	}
	for _, sort := range i.Sorts {
		if sort != "" && i.Method != "" {
			return fmt.Errorf("index sort options require btree")
		}
		switch sort {
		case "", "ASC", "DESC", "ASC NULLS FIRST", "ASC NULLS LAST", "DESC NULLS FIRST", "DESC NULLS LAST", "NULLS FIRST", "NULLS LAST":
		default:
			return fmt.Errorf("unsupported index sort %q", sort)
		}
	}
	if len(i.Include) > 0 {
		if i.Method != "" && i.Method != "gist" {
			return fmt.Errorf("INCLUDE requires btree or gist")
		}
		seen := map[string]bool{}
		for n, c := range i.Columns {
			if len(i.Expressions) <= n || i.Expressions[n] == "" {
				seen[c] = true
			}
		}
		for _, c := range i.Include {
			if seen[c] {
				return fmt.Errorf("duplicate index column %s", c)
			}
			seen[c] = true
		}
		for _, c := range i.Include {
			if err := validIdentifier(c); err != nil {
				return err
			}
		}
	}
	return nil
}

// validatePredicate accepts one conservative boolean expression. PostgreSQL
// still checks immutability and types when the index is built.
func validatePredicate(p string) error {
	if p != strings.TrimSpace(p) || p == "" || len(p) > 1024 {
		return fmt.Errorf("index predicate must be a trimmed expression of at most 1024 bytes")
	}
	if strings.Contains(p, "--") || strings.Contains(p, "/*") || strings.Contains(p, "*/") || strings.ContainsAny(p, ";$\"\\") {
		return fmt.Errorf("index predicate must not contain semicolons, comments, dollar quotes, quoted identifiers or backslashes")
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("index predicate must not contain control characters")
		}
	}
	depth := 0
	quoted := false
	for _, r := range p {
		switch {
		case r == '\'':
			quoted = !quoted
		case quoted:
		case r == '(':
			depth++
		case r == ')':
			depth--
			if depth < 0 {
				return fmt.Errorf("unbalanced parentheses in index predicate")
			}
		}
	}
	if quoted || depth != 0 {
		return fmt.Errorf("unbalanced quotes or parentheses in index predicate")
	}
	for _, word := range predicateWordsOutsideStrings(p) {
		if forbiddenPredicateWords[word] {
			return fmt.Errorf("index predicate must not contain %s", strings.ToUpper(word))
		}
	}
	return nil
}

var forbiddenPredicateWords = map[string]bool{"select": true, "insert": true, "update": true, "delete": true, "drop": true, "create": true, "alter": true, "grant": true, "revoke": true, "truncate": true, "copy": true, "execute": true, "into": true}

// predicateWords are SQL words that may appear in a predicate without naming a column.
var predicateWords = map[string]bool{"and": true, "or": true, "not": true, "is": true, "null": true, "true": true, "false": true, "unknown": true, "in": true, "between": true, "symmetric": true, "like": true, "ilike": true, "similar": true, "to": true, "escape": true, "distinct": true, "from": true, "any": true, "all": true, "some": true, "array": true, "case": true, "when": true, "then": true, "else": true, "end": true, "interval": true, "with": true, "without": true, "time": true, "zone": true, "precision": true, "varying": true}

// predicateWordsOutsideStrings returns lowercased bare words outside literals.
func predicateWordsOutsideStrings(p string) []string {
	var words []string
	scanPredicate(p, func(word string, _ bool) { words = append(words, word) })
	return words
}

// predicateIdentifiers returns lowercased bare words that may name columns:
// words outside string literals that are not function calls, type names after
// :: or known SQL words.
func predicateIdentifiers(p string) []string {
	var names []string
	scanPredicate(p, func(word string, other bool) {
		if !other && !predicateWords[word] {
			names = append(names, word)
		}
	})
	return names
}

// scanPredicate reports each bare word; other is true for function names and
// casts, which do not refer to columns.
func scanPredicate(p string, visit func(word string, other bool)) {
	isStart := func(b byte) bool { return b == '_' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' }
	isPart := func(b byte) bool { return isStart(b) || b >= '0' && b <= '9' }
	for i := 0; i < len(p); {
		b := p[i]
		switch {
		case b == '\'':
			i++
			for i < len(p) && p[i] != '\'' {
				i++
			}
			i++
		case b >= '0' && b <= '9':
			for i < len(p) && (isPart(p[i]) || p[i] == '.') {
				i++
			}
		case isStart(b):
			start := i
			for i < len(p) && isPart(p[i]) {
				i++
			}
			word := strings.ToLower(p[start:i])
			next := strings.TrimLeft(p[i:], " ")
			before := strings.TrimRight(p[:start], " ")
			other := strings.HasPrefix(next, "(") || strings.HasSuffix(before, "::")
			visit(word, other)
		default:
			i++
		}
	}
}

func predicateMentions(p, column string) bool {
	for _, name := range predicateIdentifiers(p) {
		if name == column {
			return true
		}
	}
	return false
}

// indexSQL renders the creation and removal statements of one recorded index.
func indexSQL(table string, idx Index) (up, down string) {
	var cols []string
	for i, c := range idx.Columns {
		col := quote(c)
		if len(idx.Expressions) > i && idx.Expressions[i] != "" {
			col = "(" + idx.Expressions[i] + ")"
		}
		if len(idx.Collations) > i && idx.Collations[i] != "" {
			col += " COLLATE " + quote(idx.Collations[i])
		}
		if len(idx.OpClasses) > i && idx.OpClasses[i] != "" {
			col += " " + idx.OpClasses[i]
		}
		if len(idx.Sorts) > i && idx.Sorts[i] != "" {
			col += " " + idx.Sorts[i]
		}
		cols = append(cols, col)
	}
	if idx.Constraint {
		up = "ALTER TABLE " + quote(table) + " ADD CONSTRAINT " + quote(idx.Name) + " UNIQUE (" + strings.Join(cols, ", ") + ")"
		if idx.NullsNotDistinct {
			up = strings.Replace(up, " UNIQUE (", " UNIQUE NULLS NOT DISTINCT (", 1)
		}
		if idx.Deferrable {
			up += " DEFERRABLE"
		}
		if idx.InitiallyDeferred {
			up += " INITIALLY DEFERRED"
		}
		return up + ";", "ALTER TABLE " + quote(table) + " DROP CONSTRAINT " + quote(idx.Name) + ";"
	}
	unique := ""
	if idx.Unique {
		unique = "UNIQUE "
	}
	up = "CREATE " + unique + "INDEX " + quote(idx.Name) + " ON " + quote(table)
	if idx.Method != "" {
		up += " USING " + idx.Method
	}
	up += " (" + strings.Join(cols, ", ") + ")"
	if idx.NullsNotDistinct {
		up += " NULLS NOT DISTINCT"
	}
	if len(idx.Include) > 0 {
		up += " INCLUDE (" + quotedList(idx.Include) + ")"
	}
	if idx.Where != "" {
		up += " WHERE (" + idx.Where + ")"
	}
	return up + ";", "DROP INDEX " + quote(idx.Name) + ";"
}

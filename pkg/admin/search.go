package admin

import (
	"fmt"
	"reflect"
	"strings"
	"unicode/utf8"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/schema"
)

// MaxSearchDepth bounds the number of relation hops in a dot-separated
// Config.Search or AutocompleteConfig.Search path (for example "Category.Name"
// has depth 1).
const MaxSearchDepth = 3

// SearchMode controls how each term matches a direct or related string column.
type SearchMode uint8

const (
	// SearchContains matches a case-insensitive substring (the default).
	SearchContains SearchMode = iota
	// SearchPrefix matches a case-insensitive prefix using lower(column) LIKE.
	SearchPrefix
	// SearchExact matches the whole column using PostgreSQL equality.
	SearchExact
)

type joinLink struct {
	leftCol  string
	rightCol string
}

type searchHop struct {
	targetTable      string
	joinTable        string
	deletedAtCol     string
	joinDeletedAtCol string
	// links connect the previous table (leftCol) to this hop's table (rightCol)
	// for direct relations, or the previous table (leftCol) to the join table
	// (rightCol) for many-to-many relations.
	links []joinLink
	// targetLinks connect the join table (leftCol) to targetTable (rightCol)
	// for many-to-many relations.
	targetLinks []joinLink
}

type searchTarget struct {
	column *schema.Field
	hops   []searchHop
}

var deletedAtType = reflect.TypeFor[gorm.DeletedAt]()

func softDeleteColumn(s *schema.Schema) string {
	for _, f := range s.Fields {
		if f.FieldType == deletedAtType && f.DBName != "" {
			return f.DBName
		}
	}
	return ""
}

func fieldDataType(sf *schema.Field) schema.DataType {
	if sf == nil {
		return ""
	}
	if sf.GORMDataType != "" {
		return sf.GORMDataType
	}
	return sf.DataType
}

// parseSearchTargets validates direct and related search paths on s.
// Direct paths name a string column on s; dot-separated paths traverse up to
// MaxSearchDepth GORM relations (BelongsTo, HasOne, HasMany or Many2Many) to a
// string column on the target model.
func parseSearchTargets(s *schema.Schema, paths []string) ([]searchTarget, error) {
	seen := map[string]bool{}
	targets := make([]searchTarget, 0, len(paths))
	for _, path := range paths {
		if path == "" {
			return nil, fmt.Errorf("admin search field must not be empty")
		}
		if seen[path] {
			return nil, fmt.Errorf("duplicate admin search field %s", path)
		}
		seen[path] = true
		if !strings.Contains(path, ".") {
			f := s.FieldsByName[path]
			if f == nil || f.DBName == "" {
				return nil, fmt.Errorf("unknown admin search field %q", path)
			}
			if fieldDataType(f) != schema.String {
				return nil, fmt.Errorf("admin search field %s must be a string column", path)
			}
			targets = append(targets, searchTarget{column: f})
			continue
		}
		parts := strings.Split(path, ".")
		for _, part := range parts {
			if part == "" {
				return nil, fmt.Errorf("invalid admin search path %q", path)
			}
		}
		hopNames := parts[:len(parts)-1]
		if len(hopNames) > MaxSearchDepth {
			return nil, fmt.Errorf("admin search path %q exceeds maximum relation depth %d", path, MaxSearchDepth)
		}
		curr := s
		hops := make([]searchHop, 0, len(hopNames))
		for _, seg := range hopNames {
			rel := curr.Relationships.Relations[seg]
			if rel == nil || rel.FieldSchema == nil {
				return nil, fmt.Errorf("unknown admin search relation %q in %q", seg, path)
			}
			if rel.Polymorphic != nil {
				return nil, fmt.Errorf("admin search path %q: polymorphic relation %q is not supported", path, seg)
			}
			if len(rel.References) == 0 {
				return nil, fmt.Errorf("admin search path %q: relation %q has no join references", path, seg)
			}
			hop := searchHop{
				targetTable:  rel.FieldSchema.Table,
				deletedAtCol: softDeleteColumn(rel.FieldSchema),
			}
			switch rel.Type {
			case schema.BelongsTo, schema.HasOne, schema.HasMany:
				for _, ref := range rel.References {
					if ref.PrimaryValue != "" || ref.PrimaryKey == nil || ref.ForeignKey == nil || ref.PrimaryKey.DBName == "" || ref.ForeignKey.DBName == "" {
						return nil, fmt.Errorf("admin search path %q: relation %q has unsupported reference", path, seg)
					}
					if ref.OwnPrimaryKey {
						hop.links = append(hop.links, joinLink{leftCol: ref.PrimaryKey.DBName, rightCol: ref.ForeignKey.DBName})
					} else {
						hop.links = append(hop.links, joinLink{leftCol: ref.ForeignKey.DBName, rightCol: ref.PrimaryKey.DBName})
					}
				}
			case schema.Many2Many:
				if rel.JoinTable == nil || rel.JoinTable.Table == "" {
					return nil, fmt.Errorf("admin search path %q: relation %q has no join table", path, seg)
				}
				hop.joinTable = rel.JoinTable.Table
				hop.joinDeletedAtCol = softDeleteColumn(rel.JoinTable)
				for _, ref := range rel.References {
					if ref.PrimaryValue != "" || ref.PrimaryKey == nil || ref.ForeignKey == nil || ref.PrimaryKey.DBName == "" || ref.ForeignKey.DBName == "" {
						return nil, fmt.Errorf("admin search path %q: relation %q has unsupported reference", path, seg)
					}
					if ref.OwnPrimaryKey {
						hop.links = append(hop.links, joinLink{leftCol: ref.PrimaryKey.DBName, rightCol: ref.ForeignKey.DBName})
					} else {
						hop.targetLinks = append(hop.targetLinks, joinLink{leftCol: ref.ForeignKey.DBName, rightCol: ref.PrimaryKey.DBName})
					}
				}
				if len(hop.links) == 0 || len(hop.targetLinks) == 0 {
					return nil, fmt.Errorf("admin search path %q: many-to-many relation %q has incomplete references", path, seg)
				}
			default:
				return nil, fmt.Errorf("admin search path %q: unsupported relation type %q", path, rel.Type)
			}
			hops = append(hops, hop)
			curr = rel.FieldSchema
		}
		colName := parts[len(parts)-1]
		f := curr.FieldsByName[colName]
		if f == nil || f.DBName == "" {
			return nil, fmt.Errorf("unknown admin search field %q in %q", colName, path)
		}
		if fieldDataType(f) != schema.String {
			return nil, fmt.Errorf("admin search field %s must be a string column", path)
		}
		targets = append(targets, searchTarget{column: f, hops: hops})
	}
	return targets, nil
}

type searchConfig struct {
	mode    SearchMode
	targets []searchTarget
}

func newSearchConfig(s *schema.Schema, paths []string, mode SearchMode) (searchConfig, error) {
	switch mode {
	case SearchContains, SearchPrefix, SearchExact:
	default:
		return searchConfig{}, fmt.Errorf("invalid admin SearchMode %d", mode)
	}
	targets, err := parseSearchTargets(s, paths)
	return searchConfig{mode: mode, targets: targets}, err
}

func (mode SearchMode) predicate(term string) (string, string) {
	switch mode {
	case SearchExact:
		return "? = ?", term
	case SearchPrefix:
		return `lower(?) LIKE lower(?) ESCAPE '\'`, escapeLike.Replace(term) + "%"
	default:
		return `? ILIKE ? ESCAPE '\'`, "%" + escapeLike.Replace(term) + "%"
	}
}

// applySearch filters q so that every whitespace-separated term in raw matches
// at least one search target. Related targets use correlated EXISTS subqueries
// so pagination counts stay exact, NULL foreign keys are never dropped, and
// caller Scope predicates never suffer ambiguous column names.
func applySearch(q *gorm.DB, config searchConfig, raw string) (*gorm.DB, string, error) {
	targets := config.targets
	search := strings.TrimSpace(raw)
	if search == "" || len(targets) == 0 {
		return q, search, nil
	}
	if !utf8.ValidString(search) || utf8.RuneCountInString(search) > MaxSearchRunes {
		return nil, "", fmt.Errorf("%w: search must be valid text of at most %d characters", errBadList, MaxSearchRunes)
	}
	terms := strings.Fields(search)
	if len(terms) > MaxSearchTerms {
		return nil, "", fmt.Errorf("%w: search has more than %d terms", errBadList, MaxSearchTerms)
	}
	for _, term := range terms {
		predicate, pattern := config.mode.predicate(term)
		if q.Dialector.Name() == "sqlite" && config.mode == SearchContains {
			predicate = `lower(?) LIKE lower(?) ESCAPE '\'`
		}
		matches := make([]clause.Expression, 0, len(targets))
		for _, target := range targets {
			matches = append(matches, target.matchExpr(predicate, pattern))
		}
		q = q.Where(clause.Or(matches...))
	}
	return q, search, nil
}

func (t searchTarget) matchExpr(predicate, pattern string) clause.Expression {
	if len(t.hops) == 0 {
		return clause.Expr{SQL: predicate, Vars: []any{currentColumn(t.column), pattern}}
	}
	var sql strings.Builder
	var vars []any
	var whereParts []string
	var whereVars []any

	sql.WriteString("EXISTS (SELECT 1 FROM ")
	prevAlias := clause.CurrentTable
	for i, hop := range t.hops {
		targetAlias := fmt.Sprintf("_adm_r%d", i)
		if hop.joinTable != "" {
			joinAlias := fmt.Sprintf("_adm_j%d", i)
			if i == 0 {
				sql.WriteString("? JOIN ? ON ")
				vars = append(vars, clause.Table{Name: hop.targetTable, Alias: targetAlias}, clause.Table{Name: hop.joinTable, Alias: joinAlias})
				for j, link := range hop.targetLinks {
					if j > 0 {
						sql.WriteString(" AND ")
					}
					sql.WriteString("? = ?")
					vars = append(vars, clause.Column{Table: joinAlias, Name: link.leftCol}, clause.Column{Table: targetAlias, Name: link.rightCol})
				}
				for _, link := range hop.links {
					whereParts = append(whereParts, "? = ?")
					whereVars = append(whereVars, clause.Column{Table: joinAlias, Name: link.rightCol}, clause.Column{Table: prevAlias, Name: link.leftCol})
				}
			} else {
				sql.WriteString(" JOIN ? ON ")
				vars = append(vars, clause.Table{Name: hop.joinTable, Alias: joinAlias})
				for j, link := range hop.links {
					if j > 0 {
						sql.WriteString(" AND ")
					}
					sql.WriteString("? = ?")
					vars = append(vars, clause.Column{Table: joinAlias, Name: link.rightCol}, clause.Column{Table: prevAlias, Name: link.leftCol})
				}
				sql.WriteString(" JOIN ? ON ")
				vars = append(vars, clause.Table{Name: hop.targetTable, Alias: targetAlias})
				for j, link := range hop.targetLinks {
					if j > 0 {
						sql.WriteString(" AND ")
					}
					sql.WriteString("? = ?")
					vars = append(vars, clause.Column{Table: joinAlias, Name: link.leftCol}, clause.Column{Table: targetAlias, Name: link.rightCol})
				}
			}
			if hop.joinDeletedAtCol != "" {
				whereParts = append(whereParts, "? IS NULL")
				whereVars = append(whereVars, clause.Column{Table: joinAlias, Name: hop.joinDeletedAtCol})
			}
		} else {
			if i == 0 {
				sql.WriteString("?")
				vars = append(vars, clause.Table{Name: hop.targetTable, Alias: targetAlias})
				for _, link := range hop.links {
					whereParts = append(whereParts, "? = ?")
					whereVars = append(whereVars, clause.Column{Table: targetAlias, Name: link.rightCol}, clause.Column{Table: prevAlias, Name: link.leftCol})
				}
			} else {
				sql.WriteString(" JOIN ? ON ")
				vars = append(vars, clause.Table{Name: hop.targetTable, Alias: targetAlias})
				for j, link := range hop.links {
					if j > 0 {
						sql.WriteString(" AND ")
					}
					sql.WriteString("? = ?")
					vars = append(vars, clause.Column{Table: targetAlias, Name: link.rightCol}, clause.Column{Table: prevAlias, Name: link.leftCol})
				}
			}
		}
		if hop.deletedAtCol != "" {
			whereParts = append(whereParts, "? IS NULL")
			whereVars = append(whereVars, clause.Column{Table: targetAlias, Name: hop.deletedAtCol})
		}
		prevAlias = targetAlias
	}
	whereParts = append(whereParts, predicate)
	whereVars = append(whereVars, clause.Column{Table: prevAlias, Name: t.column.DBName}, pattern)
	sql.WriteString(" WHERE ")
	sql.WriteString(strings.Join(whereParts, " AND "))
	sql.WriteByte(')')
	vars = append(vars, whereVars...)
	return clause.Expr{SQL: sql.String(), Vars: vars}
}

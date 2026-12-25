// Package pgsearch provides SQL-injection-safe PostgreSQL full-text search
// (tsvector, tsquery, ts_rank, ts_headline) and JSONB query scopes for GORM.
//
// Column and text-search configuration identifiers are validated with
// database.QuoteIdent / database.QuoteQualified; every user-supplied query,
// key, path, and option string is bound as a PostgreSQL query parameter.
package pgsearch

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode"

	"github.com/cicadalabsmv/cicadel/pkg/database"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ErrEmptyQuery reports that a search query contained no searchable text or tokens.
var ErrEmptyQuery = errors.New("pgsearch: empty search query")

// DefaultConfig is the default PostgreSQL text search configuration when
// Options.Config is empty.
const DefaultConfig = "simple"

// MaxPrefixTokens caps how many terms PrefixQuery extracts from user input.
const MaxPrefixTokens = 16

// MaxQueryRunes bounds user search input length to protect PostgreSQL query parsing.
const MaxQueryRunes = 500

// Weight assigns a PostgreSQL setweight rank label ('A'..'D') to a column.
type Weight string

const (
	WeightNone Weight = ""
	WeightA    Weight = "A"
	WeightB    Weight = "B"
	WeightC    Weight = "C"
	WeightD    Weight = "D"
)

func (w Weight) valid() bool {
	switch w {
	case WeightNone, WeightA, WeightB, WeightC, WeightD:
		return true
	default:
		return false
	}
}

// Column identifies one text column in a computed Vector, with an optional
// setweight rank ('A'..'D'). Name may be a column ("title") or table-qualified
// ("articles.title").
type Column struct {
	Name   string
	Weight Weight
}

// Vector identifies the PostgreSQL tsvector expression to search against.
// Set either TSVectorColumn (for a stored or generated tsvector column,
// typically indexed with GIN) or Columns (computed on the fly with
// to_tsvector and coalesce), not both.
type Vector struct {
	TSVectorColumn string
	Columns        []Column
}

// QueryMode selects how user search text is converted into a PostgreSQL tsquery.
type QueryMode string

const (
	// ModeWebSearch uses websearch_to_tsquery (quoted phrases, OR, -exclusions).
	// This is the default when Options.Mode is empty.
	ModeWebSearch QueryMode = "websearch"
	// ModePlain uses plainto_tsquery (AND of all normalized terms).
	ModePlain QueryMode = "plain"
	// ModePhrase uses phraseto_tsquery (adjacent ordered terms).
	ModePhrase QueryMode = "phrase"
	// ModePrefix extracts sanitized terms and matches each as a prefix (term:*),
	// suitable for typeahead/autocomplete search without exposing raw tsquery syntax.
	ModePrefix QueryMode = "prefix"
)

// Options configures full-text search matching, ranking, and headlines.
type Options struct {
	// Config names the PostgreSQL text search configuration (for example
	// "english", "simple", or "pg_catalog.english"). Empty defaults to "simple".
	Config string
	// Mode selects the tsquery parser. Empty defaults to ModeWebSearch.
	Mode QueryMode
	// CoverDensity selects ts_rank_cd instead of ts_rank.
	CoverDensity bool
	// Normalization is PostgreSQL's optional ts_rank normalization bitmask (0..63).
	Normalization int
	// RankWeights optionally supplies the PostgreSQL {D, C, B, A} weight array
	// for ts_rank / ts_rank_cd. Each weight must be finite and in [0, 1].
	RankWeights *[4]float32
}

// HeadlineOptions configures PostgreSQL ts_headline output.
// Note: ts_headline returns document text; when rendering inside HTML, either
// escape it or use plain markers and split into safe elements rather than
// injecting raw HTML.
type HeadlineOptions struct {
	StartSel          string
	StopSel           string
	MaxWords          int
	MinWords          int
	ShortWord         int
	MaxFragments      int
	FragmentDelimiter string
	HighlightAll      bool
}

// PrefixQuery converts arbitrary user text into a safe PostgreSQL prefix
// tsquery expression ("foo:* & bar:*"). It extracts only Unicode letters and
// digits, strips all tsquery operators and punctuation, and caps the result at
// MaxPrefixTokens terms. It returns "" when no searchable tokens remain.
func PrefixQuery(raw string) string {
	raw = truncateRunes(strings.TrimSpace(raw), MaxQueryRunes)
	var tokens []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() == 0 {
			return
		}
		if len(tokens) < MaxPrefixTokens {
			tokens = append(tokens, cur.String()+":*")
		}
		cur.Reset()
	}
	for _, r := range raw {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			cur.WriteRune(unicode.ToLower(r))
		} else {
			flush()
			if len(tokens) >= MaxPrefixTokens {
				break
			}
		}
	}
	flush()
	return strings.Join(tokens, " & ")
}

// Match returns a GORM scope filtering rows where v matches query.
// It returns ErrEmptyQuery when query contains no searchable text.
func Match(v Vector, query string, opts Options) (func(*gorm.DB) *gorm.DB, error) {
	cfg, err := validateConfig(opts.Config)
	if err != nil {
		return nil, err
	}
	vecSQL, vecArgs, err := buildVectorExpr(v, cfg)
	if err != nil {
		return nil, err
	}
	qSQL, qArgs, err := buildQueryExpr(query, cfg, opts.Mode)
	if err != nil {
		return nil, err
	}
	args := make([]any, 0, len(vecArgs)+len(qArgs))
	args = append(args, vecArgs...)
	args = append(args, qArgs...)
	sql := "(" + vecSQL + ") @@ " + qSQL
	return func(tx *gorm.DB) *gorm.DB {
		if tx.Dialector.Name() == "sqlite" {
			tx.AddError(fmt.Errorf("pgsearch requires PostgreSQL"))
			return tx
		}
		return tx.Where(sql, args...)
	}, nil
}

// RankExpr builds a parameterized GORM clause.Expr computing PostgreSQL
// ts_rank (or ts_rank_cd when opts.CoverDensity is true).
func RankExpr(v Vector, query string, opts Options) (clause.Expr, error) {
	cfg, err := validateConfig(opts.Config)
	if err != nil {
		return clause.Expr{}, err
	}
	if opts.Normalization < 0 || opts.Normalization > 63 {
		return clause.Expr{}, fmt.Errorf("pgsearch: normalization bitmask must be 0..63")
	}
	vecSQL, vecArgs, err := buildVectorExpr(v, cfg)
	if err != nil {
		return clause.Expr{}, err
	}
	qSQL, qArgs, err := buildQueryExpr(query, cfg, opts.Mode)
	if err != nil {
		return clause.Expr{}, err
	}

	fn := "ts_rank"
	if opts.CoverDensity {
		fn = "ts_rank_cd"
	}

	var parts []string
	var args []any
	if opts.RankWeights != nil {
		wStr, err := formatWeights(*opts.RankWeights)
		if err != nil {
			return clause.Expr{}, err
		}
		parts = append(parts, "?::float4[]")
		args = append(args, wStr)
	}
	parts = append(parts, "("+vecSQL+")")
	args = append(args, vecArgs...)
	parts = append(parts, qSQL)
	args = append(args, qArgs...)
	if opts.Normalization > 0 {
		parts = append(parts, "?")
		args = append(args, opts.Normalization)
	}
	return clause.Expr{
		SQL:  fn + "(" + strings.Join(parts, ", ") + ")",
		Vars: args,
	}, nil
}

// OrderByRank returns a GORM scope ordering results by descending relevance
// rank, followed by optional validated tieBreaker columns (such as "id") for
// deterministic pagination.
func OrderByRank(v Vector, query string, opts Options, tieBreaker ...string) (func(*gorm.DB) *gorm.DB, error) {
	rank, err := RankExpr(v, query, opts)
	if err != nil {
		return nil, err
	}
	var ties []string
	for _, col := range tieBreaker {
		q, err := quoteColumnRef(col)
		if err != nil {
			return nil, fmt.Errorf("pgsearch: invalid tie-breaker column: %w", err)
		}
		ties = append(ties, q+" ASC")
	}
	sql := rank.SQL + " DESC"
	if len(ties) > 0 {
		sql += ", " + strings.Join(ties, ", ")
	}
	orderExpr := clause.Expr{SQL: sql, Vars: rank.Vars}
	return func(tx *gorm.DB) *gorm.DB {
		if tx.Dialector.Name() == "sqlite" {
			tx.AddError(fmt.Errorf("pgsearch requires PostgreSQL"))
			return tx
		}
		return tx.Order(orderExpr)
	}, nil
}

// Search returns a GORM scope combining Match and OrderByRank.
func Search(v Vector, query string, opts Options, tieBreaker ...string) (func(*gorm.DB) *gorm.DB, error) {
	matchScope, err := Match(v, query, opts)
	if err != nil {
		return nil, err
	}
	orderScope, err := OrderByRank(v, query, opts, tieBreaker...)
	if err != nil {
		return nil, err
	}
	return func(tx *gorm.DB) *gorm.DB {
		if tx.Dialector.Name() == "sqlite" {
			tx.AddError(fmt.Errorf("pgsearch requires PostgreSQL"))
			return tx
		}
		return tx.Scopes(matchScope, orderScope)
	}, nil
}

// HeadlineExpr builds a parameterized GORM clause.Expr calling PostgreSQL
// ts_headline on column for query.
func HeadlineExpr(column, query string, opts Options, h HeadlineOptions) (clause.Expr, error) {
	cfg, err := validateConfig(opts.Config)
	if err != nil {
		return clause.Expr{}, err
	}
	qCol, err := quoteColumnRef(column)
	if err != nil {
		return clause.Expr{}, fmt.Errorf("pgsearch: invalid headline column: %w", err)
	}
	qSQL, qArgs, err := buildQueryExpr(query, cfg, opts.Mode)
	if err != nil {
		return clause.Expr{}, err
	}
	optStr, err := buildHeadlineOptionString(h)
	if err != nil {
		return clause.Expr{}, err
	}

	cfgLit := "'" + cfg + "'::regconfig"
	args := make([]any, 0, len(qArgs)+1)
	args = append(args, qArgs...)
	if optStr != "" {
		args = append(args, optStr)
		return clause.Expr{
			SQL:  "ts_headline(" + cfgLit + ", coalesce(" + qCol + ", ''), " + qSQL + ", ?)",
			Vars: args,
		}, nil
	}
	return clause.Expr{
		SQL:  "ts_headline(" + cfgLit + ", coalesce(" + qCol + ", ''), " + qSQL + ")",
		Vars: args,
	}, nil
}

func validateConfig(cfg string) (string, error) {
	if cfg == "" {
		return DefaultConfig, nil
	}
	parts := strings.Split(cfg, ".")
	if len(parts) > 2 {
		return "", fmt.Errorf("pgsearch: invalid text search config")
	}
	for _, p := range parts {
		if !database.ValidIdent(p) {
			return "", fmt.Errorf("pgsearch: invalid text search config")
		}
	}
	return cfg, nil
}

func quoteColumnRef(col string) (string, error) {
	if col == "" {
		return "", fmt.Errorf("column name is required")
	}
	parts := strings.Split(col, ".")
	if len(parts) > 2 {
		return "", fmt.Errorf("column reference may have at most table.column")
	}
	return database.QuoteQualified(parts...)
}

func buildVectorExpr(v Vector, cfg string) (string, []any, error) {
	hasTSV := v.TSVectorColumn != ""
	hasCols := len(v.Columns) > 0
	if hasTSV == hasCols {
		return "", nil, fmt.Errorf("pgsearch: Vector must specify either TSVectorColumn or Columns")
	}
	if hasTSV {
		qCol, err := quoteColumnRef(v.TSVectorColumn)
		if err != nil {
			return "", nil, fmt.Errorf("pgsearch: invalid TSVectorColumn: %w", err)
		}
		return qCol, nil, nil
	}
	cfgLit := "'" + cfg + "'::regconfig"
	parts := make([]string, 0, len(v.Columns))
	for _, c := range v.Columns {
		if !c.Weight.valid() {
			return "", nil, fmt.Errorf("pgsearch: invalid weight %q", c.Weight)
		}
		qCol, err := quoteColumnRef(c.Name)
		if err != nil {
			return "", nil, fmt.Errorf("pgsearch: invalid column: %w", err)
		}
		expr := "to_tsvector(" + cfgLit + ", coalesce(" + qCol + ", ''))"
		if c.Weight != WeightNone {
			expr = "setweight(" + expr + ", '" + string(c.Weight) + "')"
		}
		parts = append(parts, expr)
	}
	return strings.Join(parts, " || "), nil, nil
}

func buildQueryExpr(query, cfg string, mode QueryMode) (string, []any, error) {
	trimmed := truncateRunes(strings.TrimSpace(query), MaxQueryRunes)
	if trimmed == "" {
		return "", nil, ErrEmptyQuery
	}
	if mode == "" {
		mode = ModeWebSearch
	}
	cfgLit := "'" + cfg + "'::regconfig"
	switch mode {
	case ModeWebSearch:
		return "websearch_to_tsquery(" + cfgLit + ", ?)", []any{trimmed}, nil
	case ModePlain:
		return "plainto_tsquery(" + cfgLit + ", ?)", []any{trimmed}, nil
	case ModePhrase:
		return "phraseto_tsquery(" + cfgLit + ", ?)", []any{trimmed}, nil
	case ModePrefix:
		pq := PrefixQuery(trimmed)
		if pq == "" {
			return "", nil, ErrEmptyQuery
		}
		return "to_tsquery(" + cfgLit + ", ?)", []any{pq}, nil
	default:
		return "", nil, fmt.Errorf("pgsearch: unsupported query mode %q", mode)
	}
}

func formatWeights(w [4]float32) (string, error) {
	parts := make([]string, 4)
	for i, v := range w {
		if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) || v < 0 || v > 1 {
			return "", fmt.Errorf("pgsearch: rank weights must be between 0 and 1")
		}
		parts[i] = strconv.FormatFloat(float64(v), 'f', -1, 32)
	}
	return "{" + strings.Join(parts, ",") + "}", nil
}

func buildHeadlineOptionString(h HeadlineOptions) (string, error) {
	var parts []string
	checkToken := func(name, val string) error {
		if strings.ContainsAny(val, "',=\r\n\x00") {
			return fmt.Errorf("pgsearch: headline %s contains disallowed characters", name)
		}
		return nil
	}
	if h.StartSel != "" {
		if err := checkToken("StartSel", h.StartSel); err != nil {
			return "", err
		}
		parts = append(parts, "StartSel="+h.StartSel)
	}
	if h.StopSel != "" {
		if err := checkToken("StopSel", h.StopSel); err != nil {
			return "", err
		}
		parts = append(parts, "StopSel="+h.StopSel)
	}
	if h.MaxWords < 0 || h.MinWords < 0 || h.ShortWord < 0 || h.MaxFragments < 0 {
		return "", fmt.Errorf("pgsearch: headline numeric options must not be negative")
	}
	if h.MinWords > 0 && h.MaxWords > 0 && h.MinWords >= h.MaxWords {
		return "", fmt.Errorf("pgsearch: headline MinWords must be less than MaxWords")
	}
	if h.MaxWords > 0 {
		parts = append(parts, "MaxWords="+strconv.Itoa(h.MaxWords))
	}
	if h.MinWords > 0 {
		parts = append(parts, "MinWords="+strconv.Itoa(h.MinWords))
	}
	if h.ShortWord > 0 {
		parts = append(parts, "ShortWord="+strconv.Itoa(h.ShortWord))
	}
	if h.MaxFragments > 0 {
		parts = append(parts, "MaxFragments="+strconv.Itoa(h.MaxFragments))
	}
	if h.FragmentDelimiter != "" {
		if err := checkToken("FragmentDelimiter", h.FragmentDelimiter); err != nil {
			return "", err
		}
		parts = append(parts, "FragmentDelimiter="+h.FragmentDelimiter)
	}
	if h.HighlightAll {
		parts = append(parts, "HighlightAll=true")
	}
	return strings.Join(parts, ", "), nil
}

func truncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	n := 0
	for i := range s {
		if n == max {
			return s[:i]
		}
		n++
	}
	return s
}

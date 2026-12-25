// Package codegen provides deterministic, AST-driven model inspection and code
// generation for Cicadel CRUD resources, UI components, and pages.
package codegen

import (
	"fmt"
	"go/token"
	"regexp"
	"strings"
	"unicode"
)

var (
	appNameRe    = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)
	actionNameRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)
)

func parseTarget(target string) (appName, symbolName string, err error) {
	appName, symbolName, ok := strings.Cut(strings.TrimSpace(target), ":")
	if !ok || appName == "" || symbolName == "" {
		return "", "", fmt.Errorf("codegen: target %q must have the form <app>:<Name>", target)
	}
	if !appNameRe.MatchString(appName) {
		return "", "", fmt.Errorf("codegen: app name %q must be a lowercase identifier", appName)
	}
	if !isExportedIdent(symbolName) {
		return "", "", fmt.Errorf("codegen: symbol name %q must be an exported PascalCase Go identifier", symbolName)
	}
	return appName, symbolName, nil
}

func isExportedIdent(name string) bool {
	if name == "" || !token.IsIdentifier(name) || token.Lookup(name).IsKeyword() {
		return false
	}
	r := rune(name[0])
	return unicode.IsUpper(r)
}

func splitWords(s string) []string {
	if s == "" {
		return nil
	}
	runes := []rune(s)
	var words []string
	start := 0
	for i := 1; i < len(runes); i++ {
		prev := runes[i-1]
		curr := runes[i]
		var next rune
		if i+1 < len(runes) {
			next = runes[i+1]
		}
		if curr == '_' || curr == '-' {
			if i > start {
				words = append(words, string(runes[start:i]))
			}
			start = i + 1
			continue
		}
		if prev == '_' || prev == '-' {
			start = i
			continue
		}
		isBoundary := (unicode.IsLower(prev) && unicode.IsUpper(curr)) ||
			(unicode.IsDigit(prev) && unicode.IsUpper(curr)) ||
			(unicode.IsUpper(prev) && unicode.IsUpper(curr) && next != 0 && unicode.IsLower(next))
		if isBoundary {
			words = append(words, string(runes[start:i]))
			start = i
		}
	}
	if start < len(runes) {
		words = append(words, string(runes[start:]))
	}
	return words
}

func toSnakeCase(s string) string {
	words := splitWords(s)
	for i, w := range words {
		words[i] = strings.ToLower(w)
	}
	return strings.Join(words, "_")
}

func toCamelCase(s string) string {
	words := splitWords(s)
	if len(words) == 0 {
		return ""
	}
	out := strings.ToLower(words[0])
	for i := 1; i < len(words); i++ {
		w := words[i]
		if w == "" {
			continue
		}
		upper := strings.ToUpper(w)
		if upper == "ID" || upper == "URL" || upper == "API" || upper == "HTML" || upper == "CSS" || upper == "HTTP" {
			out += upper
			continue
		}
		r := []rune(strings.ToLower(w))
		r[0] = unicode.ToUpper(r[0])
		out += string(r)
	}
	if token.Lookup(out).IsKeyword() {
		out += "Val"
	}
	return out
}

func toTitleLabel(s string) string {
	words := splitWords(s)
	for i, w := range words {
		upper := strings.ToUpper(w)
		if upper == "ID" || upper == "URL" || upper == "API" || upper == "HTML" || upper == "CSS" || upper == "HTTP" {
			words[i] = upper
			continue
		}
		r := []rune(strings.ToLower(w))
		if len(r) > 0 {
			r[0] = unicode.ToUpper(r[0])
		}
		words[i] = string(r)
	}
	return strings.Join(words, " ")
}

func pluralize(snake string) string {
	if snake == "" {
		return ""
	}
	switch {
	case strings.HasSuffix(snake, "sh"),
		strings.HasSuffix(snake, "ch"),
		strings.HasSuffix(snake, "s"),
		strings.HasSuffix(snake, "x"),
		strings.HasSuffix(snake, "z"):
		return snake + "es"
	case len(snake) >= 2 && strings.HasSuffix(snake, "y") && !isVowel(snake[len(snake)-2]):
		return strings.TrimSuffix(snake, "y") + "ies"
	default:
		return snake + "s"
	}
}

func isVowel(b byte) bool {
	switch b {
	case 'a', 'e', 'i', 'o', 'u':
		return true
	default:
		return false
	}
}

func titlePlural(pascal string) string {
	words := splitWords(pascal)
	if len(words) == 0 {
		return ""
	}
	last := strings.ToLower(words[len(words)-1])
	words[len(words)-1] = pluralize(last)
	for i, w := range words {
		r := []rune(strings.ToLower(w))
		if len(r) > 0 {
			r[0] = unicode.ToUpper(r[0])
		}
		words[i] = string(r)
	}
	return strings.Join(words, " ")
}

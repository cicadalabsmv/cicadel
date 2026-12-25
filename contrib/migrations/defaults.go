package migrations

import (
	"fmt"
	"regexp"
	"strings"
)

// defaultFunctions maps the lowercased spelling of each allowed default
// expression to its recorded canonical form.
var defaultFunctions = map[string]string{
	"now()":                   "now()",
	"current_timestamp":       "CURRENT_TIMESTAMP",
	"current_date":            "CURRENT_DATE",
	"localtimestamp":          "LOCALTIMESTAMP",
	"transaction_timestamp()": "transaction_timestamp()",
	"statement_timestamp()":   "statement_timestamp()",
	"clock_timestamp()":       "clock_timestamp()",
	"gen_random_uuid()":       "gen_random_uuid()",
}

// timeDefaults may be offset by a constant interval.
var timeDefaults = map[string]bool{"now()": true, "CURRENT_TIMESTAMP": true, "CURRENT_DATE": true, "LOCALTIMESTAMP": true, "transaction_timestamp()": true, "statement_timestamp()": true, "clock_timestamp()": true}

// typedLiteralTypes are the allowed targets of a '<literal>'::<type> default.
var typedLiteralTypes = map[string]bool{"jsonb": true, "json": true, "uuid": true, "date": true, "timestamptz": true, "timestamp": true, "interval": true, "numeric": true, "text": true, "inet": true, "text[]": true, "integer[]": true, "bigint[]": true, "uuid[]": true}

var (
	typedLiteral   = regexp.MustCompile(`^'([^'\\\x00-\x1f\x7f]*)'::([A-Za-z]+(?:\[\])?)$`)
	intervalOffset = regexp.MustCompile(`(?i)^(.+) ([+-]) interval '([^']*)'$`)
	intervalBody   = regexp.MustCompile(`^[0-9]{1,6} (?:second|minute|hour|day|week|month|year)s?(?: [0-9]{1,6} (?:second|minute|hour|day|week|month|year)s?)*$`)
	spaceRun       = regexp.MustCompile(`\s+`)
	spaceParen     = regexp.MustCompile(`\s*\(\s*\)`)
)

// canonicalExpression validates an allow-listed default expression and returns
// the form recorded in state. Arbitrary SQL defaults are rejected.
func canonicalExpression(raw string) (string, error) {
	text := strings.TrimSpace(raw)
	if match := typedLiteral.FindStringSubmatch(text); match != nil {
		typ := strings.ToLower(match[2])
		if !typedLiteralTypes[typ] {
			return "", fmt.Errorf("unsupported typed literal default type %q", match[2])
		}
		return "'" + match[1] + "'::" + typ, nil
	}
	if strings.ContainsAny(text, "\x00\r\n;\\\"$") {
		return "", fmt.Errorf("unsupported default expression %q", raw)
	}
	normal := spaceParen.ReplaceAllString(spaceRun.ReplaceAllString(text, " "), "()")
	if value, ok := defaultFunctions[strings.ToLower(normal)]; ok {
		return value, nil
	}
	if match := intervalOffset.FindStringSubmatch(normal); match != nil {
		base := defaultFunctions[strings.ToLower(match[1])]
		body := strings.ToLower(match[3])
		if timeDefaults[base] && intervalBody.MatchString(body) {
			return base + " " + match[2] + " interval '" + body + "'", nil
		}
	}
	return "", fmt.Errorf("unsupported default expression %q; allowed: now(), CURRENT_TIMESTAMP, CURRENT_DATE, LOCALTIMESTAMP, transaction_timestamp(), statement_timestamp(), clock_timestamp(), gen_random_uuid(), a time default +/- interval '<n> <unit>', or '<literal>'::<type> for %s", raw, "jsonb, json, uuid, date, timestamptz, timestamp, interval, numeric, text, inet and text/integer/bigint/uuid arrays")
}

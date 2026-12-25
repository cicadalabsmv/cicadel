package fields

import (
	"database/sql/driver"
	"fmt"
	"strconv"
	"strings"
)

// Int64Array stores a one-dimensional PostgreSQL bigint[] column. A nil slice is
// stored as the empty array '{}'; use *Int64Array for a nullable column. SQL
// NULL scans as nil. NULL elements are rejected.
type Int64Array []int64

// GormDataType reports PostgreSQL bigint[].
func (Int64Array) GormDataType() string { return "bigint[]" }

// Value encodes the array literal, such as {1,2,3}.
func (a Int64Array) Value() (driver.Value, error) {
	if len(a) == 0 {
		return "{}", nil
	}
	buf := make([]byte, 0, 2+len(a)*8)
	buf = append(buf, '{')
	for i, n := range a {
		if i > 0 {
			buf = append(buf, ',')
		}
		buf = strconv.AppendInt(buf, n, 10)
	}
	buf = append(buf, '}')
	return string(buf), nil
}

// Scan parses PostgreSQL array text output.
func (a *Int64Array) Scan(src any) error {
	switch v := src.(type) {
	case nil:
		*a = nil
		return nil
	case string:
		out, err := parseInt64Array(v)
		if err != nil {
			*a = nil
			return err
		}
		*a = out
		return nil
	case []byte:
		out, err := parseInt64ArrayBytes(v)
		if err != nil {
			*a = nil
			return err
		}
		*a = out
		return nil
	default:
		*a = nil
		return fmt.Errorf("fields: cannot scan %T into Int64Array", src)
	}
}

func parseInt64Array(s string) (Int64Array, error) {
	invalid := func(reason string) error { return fmt.Errorf("fields: invalid array literal %q: %s", s, reason) }
	s = strings.TrimSpace(s)
	if len(s) < 2 || s[0] != '{' || s[len(s)-1] != '}' {
		return nil, invalid("expected {...}")
	}
	body := s[1 : len(s)-1]
	trimmed := strings.TrimSpace(body)
	if trimmed == "" {
		return Int64Array{}, nil
	}
	out := make(Int64Array, 0, strings.Count(body, ",")+1)
	i := 0
	for {
		for i < len(body) && isArraySpace(body[i]) {
			i++
		}
		if i >= len(body) {
			return nil, invalid("missing element")
		}
		var elem string
		switch body[i] {
		case '{':
			return nil, invalid("multidimensional arrays are unsupported")
		case '"':
			i++
			start := i
			hasEscape := false
			closed := false
			for i < len(body) {
				c := body[i]
				if c == '\\' {
					hasEscape = true
					i += 2
					if i > len(body) {
						return nil, invalid("unterminated escape")
					}
					continue
				}
				if c == '"' {
					closed = true
					break
				}
				i++
			}
			if !closed {
				return nil, invalid("unterminated quoted element")
			}
			if !hasEscape {
				elem = body[start:i]
			} else {
				var b strings.Builder
				b.Grow(i - start)
				for j := start; j < i; j++ {
					if body[j] == '\\' {
						j++
					}
					b.WriteByte(body[j])
				}
				elem = b.String()
			}
			i++ // skip closing quote
			for i < len(body) && isArraySpace(body[i]) {
				i++
			}
		default:
			start := i
			for i < len(body) && body[i] != ',' {
				switch body[i] {
				case '"', '{', '}', '\\':
					return nil, invalid("unexpected character in unquoted element")
				}
				i++
			}
			elem = trimRightArraySpace(body[start:i])
			if elem == "" {
				return nil, invalid("missing element")
			}
			if strings.EqualFold(elem, "NULL") {
				return nil, invalid("NULL elements are unsupported")
			}
		}
		n, err := strconv.ParseInt(elem, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("fields: invalid bigint array element %q", elem)
		}
		out = append(out, n)
		if i >= len(body) {
			return out, nil
		}
		if body[i] != ',' {
			return nil, invalid("expected comma")
		}
		i++
	}
}

func parseInt64ArrayBytes(raw []byte) (Int64Array, error) {
	// Trim outer ASCII whitespace without allocating.
	lo, hi := 0, len(raw)
	for lo < hi && isArraySpace(raw[lo]) {
		lo++
	}
	for hi > lo && isArraySpace(raw[hi-1]) {
		hi--
	}
	b := raw[lo:hi]
	if len(b) < 2 || b[0] != '{' || b[len(b)-1] != '}' {
		return nil, fmt.Errorf("fields: invalid array literal %q: expected {...}", string(raw))
	}
	body := b[1 : len(b)-1]
	// Quick empty check.
	j := 0
	for j < len(body) && isArraySpace(body[j]) {
		j++
	}
	if j == len(body) {
		return Int64Array{}, nil
	}
	// If quoted elements appear, fall back to string parser (rare for bigint[]).
	commas := 0
	for k := 0; k < len(body); k++ {
		if body[k] == ',' {
			commas++
		} else if body[k] == '"' {
			return parseInt64Array(string(raw))
		}
	}
	out := make(Int64Array, 0, commas+1)
	i := 0
	for {
		for i < len(body) && isArraySpace(body[i]) {
			i++
		}
		if i >= len(body) {
			return nil, fmt.Errorf("fields: invalid array literal %q: missing element", string(raw))
		}
		if body[i] == '{' {
			return nil, fmt.Errorf("fields: invalid array literal %q: multidimensional arrays are unsupported", string(raw))
		}
		start := i
		for i < len(body) && body[i] != ',' {
			switch body[i] {
			case '"', '{', '}', '\\':
				return nil, fmt.Errorf("fields: invalid array literal %q: unexpected character in unquoted element", string(raw))
			}
			i++
		}
		end := i
		for end > start && isArraySpace(body[end-1]) {
			end--
		}
		tok := body[start:end]
		if len(tok) == 0 {
			return nil, fmt.Errorf("fields: invalid array literal %q: missing element", string(raw))
		}
		if len(tok) == 4 && (tok[0]|0x20) == 'n' && (tok[1]|0x20) == 'u' && (tok[2]|0x20) == 'l' && (tok[3]|0x20) == 'l' {
			return nil, fmt.Errorf("fields: invalid array literal %q: NULL elements are unsupported", string(raw))
		}
		n, ok := parseInt64Bytes(tok)
		if !ok {
			return nil, fmt.Errorf("fields: invalid bigint array element %q", string(tok))
		}
		out = append(out, n)
		if i >= len(body) {
			return out, nil
		}
		i++ // skip ','
	}
}

func parseInt64Bytes(b []byte) (int64, bool) {
	if len(b) == 0 {
		return 0, false
	}
	neg := false
	i := 0
	if b[0] == '-' {
		neg = true
		i = 1
	} else if b[0] == '+' {
		i = 1
	}
	if i >= len(b) {
		return 0, false
	}
	var limit uint64 = 1<<63 - 1
	if neg {
		limit = 1 << 63
	}
	var acc uint64
	for ; i < len(b); i++ {
		c := b[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		d := uint64(c - '0')
		if acc > (limit-d)/10 {
			return 0, false
		}
		acc = acc*10 + d
	}
	if neg {
		if acc == 1<<63 {
			return -1 << 63, true
		}
		return -int64(acc), true
	}
	return int64(acc), true
}

func trimRightArraySpace(s string) string {
	end := len(s)
	for end > 0 && isArraySpace(s[end-1]) {
		end--
	}
	return s[:end]
}

// TextArray stores a one-dimensional PostgreSQL text[] column. A nil slice is
// stored as the empty array '{}'; use *TextArray for a nullable column. SQL NULL
// scans as nil. NULL elements are rejected; the quoted string "NULL" is text.
type TextArray []string

// GormDataType reports PostgreSQL text[].
func (TextArray) GormDataType() string { return "text[]" }

// Value encodes the array literal, quoting every element.
func (a TextArray) Value() (driver.Value, error) {
	if len(a) == 0 {
		return "{}", nil
	}
	total := 2 + len(a)*3 - 1
	for _, s := range a {
		total += len(s)
	}
	var b strings.Builder
	b.Grow(total)
	b.WriteByte('{')
	for i, s := range a {
		if strings.IndexByte(s, 0) >= 0 {
			return nil, fmt.Errorf("fields: text array element contains a NUL byte")
		}
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteByte('"')
		for j := 0; j < len(s); j++ {
			if s[j] == '"' || s[j] == '\\' {
				b.WriteByte('\\')
			}
			b.WriteByte(s[j])
		}
		b.WriteByte('"')
	}
	b.WriteByte('}')
	return b.String(), nil
}

// Scan parses PostgreSQL array text output.
func (a *TextArray) Scan(src any) error {
	elements, null, err := scanArray(src, "TextArray")
	if err != nil || null {
		*a = nil
		return err
	}
	*a = TextArray(elements)
	return nil
}

func scanArray(src any, name string) (elements []string, null bool, err error) {
	switch v := src.(type) {
	case nil:
		return nil, true, nil
	case string:
		elements, err = parseArray(v)
	case []byte:
		elements, err = parseArray(string(v))
	default:
		return nil, false, fmt.Errorf("fields: cannot scan %T into %s", src, name)
	}
	return elements, false, err
}

// parseArray parses the text form of a one-dimensional PostgreSQL array with
// the default comma delimiter. Elements may be bare or double-quoted with
// backslash escapes. Bare NULL elements, nested arrays and explicit dimension
// decorations such as [0:1]={...} are rejected.
func parseArray(s string) ([]string, error) {
	invalid := func(reason string) error { return fmt.Errorf("fields: invalid array literal %q: %s", s, reason) }
	s = strings.TrimSpace(s)
	if len(s) < 2 || s[0] != '{' || s[len(s)-1] != '}' {
		return nil, invalid("expected {...}")
	}
	body := s[1 : len(s)-1]
	if strings.TrimSpace(body) == "" {
		return []string{}, nil
	}
	elements := make([]string, 0, strings.Count(body, ",")+1)
	i := 0
	for {
		for i < len(body) && isArraySpace(body[i]) {
			i++
		}
		if i >= len(body) {
			return nil, invalid("missing element")
		}
		var elem string
		switch body[i] {
		case '{':
			return nil, invalid("multidimensional arrays are unsupported")
		case '"':
			i++
			start := i
			hasEscape := false
			closed := false
			for i < len(body) {
				c := body[i]
				if c == '\\' {
					hasEscape = true
					i += 2
					if i > len(body) {
						return nil, invalid("unterminated escape")
					}
					continue
				}
				if c == '"' {
					closed = true
					break
				}
				i++
			}
			if !closed {
				return nil, invalid("unterminated quoted element")
			}
			if !hasEscape {
				elem = body[start:i]
			} else {
				var b strings.Builder
				b.Grow(i - start)
				for j := start; j < i; j++ {
					if body[j] == '\\' {
						j++
					}
					b.WriteByte(body[j])
				}
				elem = b.String()
			}
			i++ // skip closing quote
			for i < len(body) && isArraySpace(body[i]) {
				i++
			}
		default:
			start := i
			for i < len(body) && body[i] != ',' {
				switch body[i] {
				case '"', '{', '}', '\\':
					return nil, invalid("unexpected character in unquoted element")
				}
				i++
			}
			bare := trimRightArraySpace(body[start:i])
			if bare == "" {
				return nil, invalid("missing element")
			}
			if strings.EqualFold(bare, "NULL") {
				return nil, invalid("NULL elements are unsupported")
			}
			elem = bare
		}
		elements = append(elements, elem)
		if i >= len(body) {
			return elements, nil
		}
		if body[i] != ',' {
			return nil, invalid("expected comma")
		}
		i++
	}
}

func isArraySpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f'
}

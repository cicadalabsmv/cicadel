package settings

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
)

// maxDotenvBytes bounds the size of a .env file LoadDotenv reads.
const maxDotenvBytes = 1 << 20

// LoadDotenv sets process environment variables from the dotenv file at path
// for development. A missing file is not an error. Variables already present
// in the environment, even with an empty value, are never overridden, so real
// environment variables always win. Errors name the line but never a value.
//
// Generated projects call LoadDotenv(".env") at the start of manage.go.
// Production should supply real environment variables and not ship a .env.
func LoadDotenv(path string) error {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	if len(data) > maxDotenvBytes {
		return fmt.Errorf("%s is larger than 1 MiB", path)
	}
	values, err := ParseDotenv(data)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	for key, value := range values {
		if _, set := os.LookupEnv(key); set {
			continue
		}
		if err := os.Setenv(key, value); err != nil {
			return fmt.Errorf("%s: set %s: %w", path, key, err)
		}
	}
	return nil
}

// ParseDotenv parses dotenv data: one KEY=VALUE per line, with an optional
// "export " prefix, blank lines and # comments. Values are unquoted (trimmed,
// ending at " #"), single-quoted (literal) or double-quoted (with the escapes
// \n \r \t \" \\ and \$). Nothing is expanded or executed: $VAR and $(cmd)
// stay literal text. A later assignment of the same key wins.
func ParseDotenv(data []byte) (map[string]string, error) {
	text := strings.TrimPrefix(string(data), "\xef\xbb\xbf")
	values := map[string]string{}
	for i, line := range strings.Split(text, "\n") {
		key, value, ok, err := parseDotenvLine(strings.TrimSuffix(line, "\r"))
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", i+1, err)
		}
		if ok {
			values[key] = value
		}
	}
	return values, nil
}

func parseDotenvLine(line string) (key, value string, ok bool, err error) {
	line = strings.TrimLeft(line, " \t")
	if line == "" || line[0] == '#' {
		return "", "", false, nil
	}
	if rest, found := strings.CutPrefix(line, "export"); found && rest != "" && (rest[0] == ' ' || rest[0] == '\t') {
		line = strings.TrimLeft(rest, " \t")
	}
	n := 0
	for n < len(line) && (line[n] == '_' || line[n] >= 'A' && line[n] <= 'Z' || line[n] >= 'a' && line[n] <= 'z' || n > 0 && line[n] >= '0' && line[n] <= '9') {
		n++
	}
	if n == 0 {
		return "", "", false, errors.New("expected a variable name")
	}
	key, rest := line[:n], strings.TrimLeft(line[n:], " \t")
	if rest == "" || rest[0] != '=' {
		return "", "", false, errors.New("expected = after the variable name")
	}
	rest = strings.TrimLeft(rest[1:], " \t")
	var tail string
	switch {
	case rest == "":
	case rest[0] == '\'':
		end := strings.IndexByte(rest[1:], '\'')
		if end < 0 {
			return "", "", false, errors.New("unterminated single quote")
		}
		value, tail = rest[1:1+end], rest[2+end:]
	case rest[0] == '"':
		var b strings.Builder
		i := 1
		for ; i < len(rest) && rest[i] != '"'; i++ {
			c := rest[i]
			if c == '\\' {
				if i++; i == len(rest) {
					break
				}
				switch rest[i] {
				case 'n':
					c = '\n'
				case 'r':
					c = '\r'
				case 't':
					c = '\t'
				case '"', '\\', '$':
					c = rest[i]
				default:
					return "", "", false, errors.New("unsupported escape in double quotes")
				}
			}
			b.WriteByte(c)
		}
		if i >= len(rest) {
			return "", "", false, errors.New("unterminated double quote")
		}
		value, tail = b.String(), rest[i+1:]
	default:
		value = rest
		if j := strings.Index(value, " #"); j >= 0 {
			value = value[:j]
		}
		if j := strings.Index(value, "\t#"); j >= 0 {
			value = value[:j]
		}
		value = strings.TrimRight(value, " \t")
	}
	if tail = strings.TrimLeft(tail, " \t"); tail != "" && tail[0] != '#' {
		return "", "", false, errors.New("unexpected text after the closing quote")
	}
	if strings.IndexByte(value, 0) >= 0 {
		return "", "", false, errors.New("values must not contain NUL")
	}
	return key, value, true, nil
}

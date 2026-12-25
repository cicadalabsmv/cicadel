package diagnostics

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

type Frame struct {
	Function string `json:"function"`
	File     string `json:"file"`
	Line     int    `json:"line"`
	Excerpt  string `json:"excerpt,omitempty"`
}

type Stack struct {
	App       []Frame `json:"app_frames,omitempty"`
	Framework []Frame `json:"framework_frames,omitempty"`
}

var position = regexp.MustCompile(`^\s+(.+\.go):(\d+)(?:\s|$)`)

// ParseStack omits argument addresses and only allows project files to be
// inspected. enrich operates on relative paths before display redaction.
func ParseStack(root, stack string, clean func(string) string, enrich func(*Frame)) Stack {
	var result Stack
	var previous string
	for line := range strings.SplitSeq(stack, "\n") {
		m := position.FindStringSubmatch(line)
		if m == nil {
			previous = line
			continue
		}
		n, _ := strconv.Atoi(m[2])
		fn := previous
		if i := strings.LastIndexByte(fn, '('); i >= 0 {
			fn = fn[:i]
		}
		f := Frame{Function: clean(fn), File: m[1], Line: n}
		name := f.File
		if filepath.IsAbs(name) {
			name, _ = filepath.Rel(root, name)
		}
		if filepath.IsLocal(name) && !strings.HasPrefix(filepath.ToSlash(name), "vendor/") {
			f.File = filepath.ToSlash(name)
			enrich(&f)
			f.File = clean(f.File)
			result.App = append(result.App, f)
		} else {
			f.File = clean(filepath.ToSlash(f.File))
			result.Framework = append(result.Framework, f)
		}
		if len(result.App)+len(result.Framework) >= 128 {
			break
		}
	}
	return result
}

// Excerpt reads at most five lines on either side of a local source position.
func Excerpt(root, name string, line int, clean func(string) string) string {
	f, err := os.OpenInRoot(root, name)
	if err != nil {
		return ""
	}
	defer f.Close()
	var excerpt strings.Builder
	scanner := bufio.NewScanner(io.LimitReader(f, 4<<20))
	for n := 1; n <= line+5 && scanner.Scan(); n++ {
		if n < line-5 {
			continue
		}
		mark := " "
		if n == line {
			mark = ">"
		}
		text := clean(scanner.Text())
		fmt.Fprintf(&excerpt, "%s %4d | %.1024s\n", mark, n, text)
	}
	return excerpt.String()
}

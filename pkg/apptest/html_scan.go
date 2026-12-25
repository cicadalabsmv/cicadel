package apptest

import (
	"bytes"
	"html"
	"strings"
)

type htmlForm struct {
	Method  string
	HasCSRF bool
}

type htmlPageInfo struct {
	Title  string
	Links  []string
	Forms  []htmlForm
	Inputs map[string]string
}

// scanHTML extracts title text, anchor href targets, form CSRF status, and
// input name/value pairs using a lightweight stdlib-only HTML scanner.
func scanHTML(body []byte) htmlPageInfo {
	info := htmlPageInfo{
		Inputs: map[string]string{},
	}
	var (
		inTitle   bool
		seenTitle bool
		titleBuf  strings.Builder
		openForm  *htmlForm
	)

	closeOpenForm := func() {
		if openForm != nil {
			info.Forms = append(info.Forms, *openForm)
			openForm = nil
		}
	}

	i := 0
	n := len(body)
	for i < n {
		lt := bytes.IndexByte(body[i:], '<')
		if lt < 0 {
			if inTitle && !seenTitle {
				titleBuf.Write(body[i:])
			}
			break
		}
		if lt > 0 && inTitle && !seenTitle {
			titleBuf.Write(body[i : i+lt])
		}
		i += lt
		if i+1 >= n {
			break
		}

		// Skip HTML comments <!-- ... -->.
		if bytes.HasPrefix(body[i:], []byte("<!--")) {
			end := bytes.Index(body[i+4:], []byte("-->"))
			if end < 0 {
				break
			}
			i += 4 + end + 3
			continue
		}

		// Skip declarations / processing instructions such as <!DOCTYPE ...>.
		if body[i+1] == '!' || body[i+1] == '?' {
			end := bytes.IndexByte(body[i+1:], '>')
			if end < 0 {
				break
			}
			i += 1 + end + 1
			continue
		}

		// Find tag end outside attribute quotes.
		tagEnd := findTagEnd(body, i+1)
		if tagEnd < 0 {
			break
		}
		rawTag := body[i+1 : tagEnd]
		i = tagEnd + 1

		closing := false
		trimmed := bytes.TrimSpace(rawTag)
		if len(trimmed) == 0 {
			continue
		}
		if trimmed[0] == '/' {
			closing = true
			trimmed = bytes.TrimSpace(trimmed[1:])
		}
		name, attrBytes := splitTagName(trimmed)
		if name == "" {
			continue
		}

		if closing {
			switch name {
			case "title":
				if inTitle && !seenTitle {
					info.Title = strings.TrimSpace(html.UnescapeString(titleBuf.String()))
					seenTitle = true
				}
				inTitle = false
			case "form":
				closeOpenForm()
			}
			continue
		}

		// Skip raw text elements so script/style contents are not parsed as tags.
		if name == "script" || name == "style" {
			end := findClosingRawTag(body[i:], name)
			if end < 0 {
				break
			}
			i += end
			continue
		}

		attrs := parseAttributes(attrBytes)
		switch name {
		case "title":
			if !seenTitle {
				inTitle = true
				titleBuf.Reset()
			}
		case "a":
			if href, ok := attrs["href"]; ok {
				info.Links = append(info.Links, html.UnescapeString(href))
			}
		case "form":
			closeOpenForm()
			method := strings.ToLower(strings.TrimSpace(html.UnescapeString(attrs["method"])))
			if method == "" {
				method = "get"
			}
			openForm = &htmlForm{Method: method}
		case "input":
			inputName := strings.TrimSpace(html.UnescapeString(attrs["name"]))
			if inputName != "" {
				val := html.UnescapeString(attrs["value"])
				if _, exists := info.Inputs[inputName]; !exists {
					info.Inputs[inputName] = val
				}
				if openForm != nil && inputName == "csrf_token" {
					if _, disabled := attrs["disabled"]; !disabled {
						openForm.HasCSRF = true
					}
				}
			}
		}
	}
	closeOpenForm()
	return info
}

func findTagEnd(b []byte, start int) int {
	var quote byte
	for idx := start; idx < len(b); idx++ {
		c := b[idx]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if c == '>' {
			return idx
		}
	}
	return -1
}

func splitTagName(raw []byte) (string, []byte) {
	end := 0
	for end < len(raw) && !isHTMLSpace(raw[end]) && raw[end] != '/' {
		end++
	}
	if end == 0 {
		return "", nil
	}
	name := strings.ToLower(string(raw[:end]))
	return name, raw[end:]
}

func findClosingRawTag(rest []byte, tag string) int {
	needle := []byte("</" + tag)
	idx := 0
	for idx < len(rest) {
		pos := indexFold(rest[idx:], needle)
		if pos < 0 {
			return -1
		}
		after := idx + pos + len(needle)
		if after < len(rest) && !isHTMLSpace(rest[after]) && rest[after] != '>' {
			idx = after
			continue
		}
		gt := bytes.IndexByte(rest[after:], '>')
		if gt < 0 {
			return -1
		}
		return after + gt + 1
	}
	return -1
}

func indexFold(haystack, needle []byte) int {
	if len(needle) == 0 {
		return 0
	}
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if bytes.EqualFold(haystack[i:i+len(needle)], needle) {
			return i
		}
	}
	return -1
}

func parseAttributes(b []byte) map[string]string {
	attrs := map[string]string{}
	i := 0
	n := len(b)
	for i < n {
		for i < n && (isHTMLSpace(b[i]) || b[i] == '/') {
			i++
		}
		if i >= n {
			break
		}
		nameStart := i
		for i < n && !isHTMLSpace(b[i]) && b[i] != '=' && b[i] != '/' {
			i++
		}
		key := strings.ToLower(string(b[nameStart:i]))
		if key == "" {
			i++
			continue
		}
		for i < n && isHTMLSpace(b[i]) {
			i++
		}
		if i >= n || b[i] != '=' {
			if _, exists := attrs[key]; !exists {
				attrs[key] = ""
			}
			continue
		}
		i++ // skip '='
		for i < n && isHTMLSpace(b[i]) {
			i++
		}
		if i >= n {
			attrs[key] = ""
			break
		}
		var val string
		if b[i] == '"' || b[i] == '\'' {
			q := b[i]
			i++
			valStart := i
			for i < n && b[i] != q {
				i++
			}
			val = string(b[valStart:i])
			if i < n {
				i++
			}
		} else {
			valStart := i
			for i < n && !isHTMLSpace(b[i]) {
				i++
			}
			val = string(b[valStart:i])
		}
		if _, exists := attrs[key]; !exists {
			attrs[key] = val
		}
	}
	return attrs
}

func isHTMLSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f'
}

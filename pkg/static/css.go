package static

import (
	"bytes"
	"fmt"
	"path"
	"regexp"
	"strings"
)

// cssReference matches url(...) in its three quoting forms and the string form
// of @import. Exactly one capture group holds the reference.
var cssReference = regexp.MustCompile(`(?i)url\(\s*(?:"([^"\n]*)"|'([^'\n]*)'|([^)'"\s]*))\s*\)|@import\s+(?:"([^"\n]*)"|'([^'\n]*)')`)

// Only needed during construction. Unmodified CSS is served from its source.
type stylesheet struct {
	data     []byte
	matches  [][]int
	visiting bool
}

// rewriteStylesheet points references inside published .css files at the
// hashed names of the files they load (fonts, images, other stylesheets), the
// way Django's ManifestStaticFilesStorage does, then hashes each stylesheet
// over its rewritten content so a changed font also busts the stylesheet.
// Stylesheets are processed in dependency order; an @import or url() cycle
// between stylesheets is an error. References to files that are not
// published, external URLs, data: URIs and fragments are left unchanged.
func (m *Manifest) rewriteStylesheet(e *entry, styles map[*entry]*stylesheet) error {
	if e.Digest != "" {
		return nil
	}
	css := styles[e]
	if css.visiting {
		return fmt.Errorf("static app %s: stylesheet %s imports itself through a cycle", e.App, e.Name)
	}
	css.visiting = true
	var out bytes.Buffer
	last := 0
	for _, match := range css.matches {
		start, end := -1, -1
		for g := 1; g <= 5; g++ {
			if match[2*g] >= 0 {
				start, end = match[2*g], match[2*g+1]
				break
			}
		}
		if start < 0 {
			continue
		}
		target, rewrite := m.cssTarget(e, string(css.data[start:end]))
		if target == nil {
			continue
		}
		if styles[target] != nil {
			if err := m.rewriteStylesheet(target, styles); err != nil {
				return err
			}
		}
		out.Write(css.data[last:start])
		out.WriteString(rewrite(target))
		last = end
	}
	css.visiting = false
	if last != 0 {
		out.Write(css.data[last:])
		e.data = out.Bytes()
		css.data = e.data
	}
	e.hashBytes(css.data)
	return nil
}

// cssTarget resolves one reference from stylesheet e. Relative references
// resolve against the stylesheet's directory (and may reach another app's
// files with ../); absolute references must start with the static URL prefix.
// It returns nil for anything that is not a published file.
func (m *Manifest) cssTarget(e *entry, ref string) (*entry, func(*entry) string) {
	ref = strings.TrimSpace(ref)
	name, suffix := ref, ""
	if i := strings.IndexAny(ref, "?#"); i >= 0 {
		name, suffix = ref[:i], ref[i:]
	}
	if name == "" {
		return nil, nil
	}
	if strings.HasPrefix(name, m.base) {
		target := m.byName[strings.TrimPrefix(name, m.base)]
		if target == nil || target == e {
			return nil, nil
		}
		return target, func(t *entry) string { return m.base + t.App + "/" + t.Hashed + suffix }
	}
	if strings.HasPrefix(name, "/") || strings.Contains(name, ":") || strings.Contains(name, "\\") {
		return nil, nil // site paths outside the static prefix, schemes (data:, https:) and odd paths
	}
	key := path.Join(e.App, path.Dir(e.Name), name)
	target := m.byName[key]
	if target == nil || target == e {
		return nil, nil
	}
	dir := path.Dir(name)
	return target, func(t *entry) string {
		base := path.Base(t.Hashed)
		if dir == "." {
			return base + suffix
		}
		return dir + "/" + base + suffix
	}
}

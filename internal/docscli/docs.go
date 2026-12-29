// Package docscli implements the offline "cicadel docs" CLI subcommand.
package docscli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/cicadalabsmv/cicadel/docs"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/docs/skills"
)

const usageText = "usage: cicadel docs [--list | --search QUERY | TOPIC] [--json]"

const modulePath = "github.com/cicadalabsmv/cicadel"

// Options configures how docscli locates documentation files. Zero values
// use automatic discovery (checkout, Go module cache, source path, embed).
type Options struct {
	Dir        string
	WorkDir    string
	ForceEmbed bool
}

// Topic describes a single Markdown guide or skill document.
type Topic struct {
	Slug    string `json:"slug"`
	Title   string `json:"title"`
	Path    string `json:"path"`
	Kind    string `json:"kind"`
	content string
}

// ListResult is the JSON payload for "cicadel docs --list --json".
type ListResult struct {
	Source string  `json:"source"`
	Topics []Topic `json:"topics"`
}

// TopicResult is the JSON payload for "cicadel docs <topic> --json".
type TopicResult struct {
	Slug    string `json:"slug"`
	Title   string `json:"title"`
	Path    string `json:"path"`
	Kind    string `json:"kind"`
	Content string `json:"content"`
}

// SearchMatch represents a single heading or content match from --search.
type SearchMatch struct {
	Topic   string `json:"topic"`
	Title   string `json:"title"`
	File    string `json:"file"`
	Line    int    `json:"line"`
	Heading string `json:"heading"`
	Snippet string `json:"snippet"`
	score   int
}

// SearchResult is the JSON payload for "cicadel docs --search <query> --json".
type SearchResult struct {
	Query   string        `json:"query"`
	Matches []SearchMatch `json:"matches"`
}

type errorJSON struct {
	Error       string   `json:"error"`
	Suggestions []string `json:"suggestions,omitempty"`
}

// Run executes the "cicadel docs" command using automatic source discovery.
func Run(ctx context.Context, args []string, out io.Writer) error {
	return RunWithOptions(ctx, args, out, Options{})
}

// RunWithOptions executes the "cicadel docs" command with explicit options.
func RunWithOptions(ctx context.Context, args []string, out io.Writer, opts Options) error {
	parsed, showHelp, err := parseArgs(args)
	if err != nil {
		return err
	}
	if showHelp {
		_, err := fmt.Fprintln(out, usageText)
		return err
	}

	src := locate(ctx, opts)
	topics, err := loadTopics(src)
	if err != nil {
		return err
	}

	switch {
	case parsed.list:
		return writeList(out, src.origin, topics, parsed.jsonOutput)
	case parsed.hasSearch:
		return writeSearch(out, topics, parsed.search, parsed.jsonOutput)
	default:
		return writeTopic(out, topics, parsed.topic, parsed.jsonOutput)
	}
}

type parsedArgs struct {
	list       bool
	hasSearch  bool
	search     string
	topic      string
	jsonOutput bool
}

func parseArgs(args []string) (parsedArgs, bool, error) {
	var parsed parsedArgs
	var positional []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--help" || arg == "-h" || (len(positional) == 0 && i == 0 && arg == "help"):
			return parsed, true, nil
		case arg == "--json" || arg == "-json":
			parsed.jsonOutput = true
		case arg == "--list" || arg == "-list":
			parsed.list = true
		case arg == "--search" || arg == "-search":
			if i+1 >= len(args) {
				return parsed, false, management.UsageError{Err: errors.New("--search requires a query\n" + usageText)}
			}
			i++
			parsed.hasSearch = true
			parsed.search = args[i]
		case strings.HasPrefix(arg, "--search="):
			parsed.hasSearch = true
			parsed.search = strings.TrimPrefix(arg, "--search=")
		case strings.HasPrefix(arg, "-search="):
			parsed.hasSearch = true
			parsed.search = strings.TrimPrefix(arg, "-search=")
		case strings.HasPrefix(arg, "-"):
			return parsed, false, management.UsageError{Err: fmt.Errorf("unknown flag %q\n%s", arg, usageText)}
		default:
			positional = append(positional, arg)
		}
	}

	if parsed.hasSearch && strings.TrimSpace(parsed.search) == "" {
		return parsed, false, management.UsageError{Err: errors.New("--search query must not be empty\n" + usageText)}
	}
	if parsed.list && parsed.hasSearch {
		return parsed, false, management.UsageError{Err: errors.New("--list and --search cannot be combined\n" + usageText)}
	}
	if (parsed.list || parsed.hasSearch) && len(positional) > 0 {
		return parsed, false, management.UsageError{Err: errors.New("unexpected topic argument with --list or --search\n" + usageText)}
	}
	if !parsed.list && !parsed.hasSearch {
		if len(positional) == 0 {
			return parsed, false, management.UsageError{Err: errors.New(usageText)}
		}
		if len(positional) > 1 {
			return parsed, false, management.UsageError{Err: fmt.Errorf("expected a single topic, got %d\n%s", len(positional), usageText)}
		}
		parsed.topic = positional[0]
	}
	return parsed, false, nil
}

type docSource struct {
	origin   string
	docsFS   fs.FS
	skillsFS fs.FS
}

func locate(ctx context.Context, opts Options) docSource {
	if opts.ForceEmbed {
		return docSource{origin: "embedded", docsFS: docs.FS, skillsFS: skills.FS}
	}
	if opts.Dir != "" {
		if src, ok := dirSource("dir", opts.Dir); ok {
			return src
		}
	}
	workDir := opts.WorkDir
	if workDir == "" {
		workDir, _ = os.Getwd()
	}
	if workDir != "" {
		if root, ok := findCheckoutRoot(workDir); ok {
			if src, ok := dirSource("checkout", root); ok {
				return src
			}
		}
		if modDir := resolveModuleDir(ctx, workDir); modDir != "" {
			if src, ok := dirSource("module", modDir); ok {
				return src
			}
		}
	}
	if _, file, _, ok := runtime.Caller(0); ok {
		root := filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
		if isCicadelRoot(root) {
			if src, ok := dirSource("source", root); ok {
				return src
			}
		}
	}
	return docSource{origin: "embedded", docsFS: docs.FS, skillsFS: skills.FS}
}

func dirSource(origin, root string) (docSource, bool) {
	docsDir := filepath.Join(root, "docs")
	info, err := os.Stat(docsDir)
	if err != nil || !info.IsDir() {
		return docSource{}, false
	}
	var skillsFS fs.FS
	skillsDir := filepath.Join(root, "docs", "skills")
	if sInfo, err := os.Stat(skillsDir); err == nil && sInfo.IsDir() {
		skillsFS = os.DirFS(skillsDir)
	} else {
		skillsFS = skills.FS
	}
	return docSource{
		origin:   origin,
		docsFS:   os.DirFS(docsDir),
		skillsFS: skillsFS,
	}, true
}

func findCheckoutRoot(start string) (string, bool) {
	dir, err := filepath.Abs(start)
	if err != nil {
		return "", false
	}
	for {
		if isCicadelRoot(dir) {
			return dir, true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}
		dir = parent
	}
}

func isCicadelRoot(dir string) bool {
	data, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		return false
	}
	firstLine, _, _ := strings.Cut(string(data), "\n")
	if strings.TrimSpace(firstLine) != "module "+modulePath {
		return false
	}
	info, err := os.Stat(filepath.Join(dir, "docs"))
	return err == nil && info.IsDir()
}

func resolveModuleDir(ctx context.Context, workDir string) string {
	cmd := exec.CommandContext(ctx, "go", "list", "-m", "-f", "{{.Dir}}", modulePath)
	cmd.Dir = workDir
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func loadTopics(src docSource) ([]Topic, error) {
	var topics []Topic

	if err := collectDocs(src.docsFS, &topics); err != nil {
		return nil, err
	}
	if err := collectSkills(src.skillsFS, &topics); err != nil {
		return nil, err
	}

	sort.Slice(topics, func(i, j int) bool {
		return topics[i].Slug < topics[j].Slug
	})
	return topics, nil
}

func collectDocs(fsys fs.FS, out *[]Topic) error {
	if fsys == nil {
		return nil
	}
	patterns := []string{"*.md", "reference/*.md"}
	for _, pattern := range patterns {
		matches, err := fs.Glob(fsys, pattern)
		if err != nil {
			return err
		}
		for _, rel := range matches {
			body, err := readNormalized(fsys, rel)
			if err != nil {
				return err
			}
			slug := strings.TrimSuffix(rel, ".md")
			*out = append(*out, Topic{
				Slug:    slug,
				Title:   extractTitle(body, slug),
				Path:    path.Join("docs", rel),
				Kind:    "doc",
				content: body,
			})
		}
	}
	return nil
}

func collectSkills(fsys fs.FS, out *[]Topic) error {
	if fsys == nil {
		return nil
	}
	skillFiles, err := fs.Glob(fsys, "*/SKILL.md")
	if err != nil {
		return err
	}
	for _, rel := range skillFiles {
		body, err := readNormalized(fsys, rel)
		if err != nil {
			return err
		}
		name := strings.TrimSuffix(rel, "/SKILL.md")
		slug := path.Join("skills", name)
		*out = append(*out, Topic{
			Slug:    slug,
			Title:   extractTitle(body, name),
			Path:    path.Join("skills", rel),
			Kind:    "skill",
			content: body,
		})
	}
	refFiles, err := fs.Glob(fsys, "*/references/*.md")
	if err != nil {
		return err
	}
	for _, rel := range refFiles {
		body, err := readNormalized(fsys, rel)
		if err != nil {
			return err
		}
		parts := strings.Split(rel, "/")
		if len(parts) != 3 {
			continue
		}
		slug := path.Join("skills", parts[0], strings.TrimSuffix(parts[2], ".md"))
		*out = append(*out, Topic{
			Slug:    slug,
			Title:   extractTitle(body, slug),
			Path:    path.Join("skills", rel),
			Kind:    "skill",
			content: body,
		})
	}
	return nil
}

func readNormalized(fsys fs.FS, rel string) (string, error) {
	b, err := fs.ReadFile(fsys, rel)
	if err != nil {
		return "", err
	}
	return strings.ReplaceAll(string(b), "\r\n", "\n"), nil
}

func extractTitle(body, fallback string) string {
	lines := strings.Split(body, "\n")
	i := 0
	if len(lines) > 0 && strings.TrimSpace(lines[0]) == "---" {
		for i = 1; i < len(lines); i++ {
			if strings.TrimSpace(lines[i]) == "---" {
				i++
				break
			}
		}
	}
	for ; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if strings.HasPrefix(line, "# ") {
			if title := strings.TrimSpace(strings.TrimPrefix(line, "# ")); title != "" {
				return title
			}
		}
	}
	return fallback
}

func writeList(out io.Writer, origin string, topics []Topic, jsonOutput bool) error {
	if jsonOutput {
		res := ListResult{Source: origin, Topics: topics}
		if res.Topics == nil {
			res.Topics = []Topic{}
		}
		return writeJSON(out, res)
	}
	slugWidth := 0
	for _, t := range topics {
		if len(t.Slug) > slugWidth {
			slugWidth = len(t.Slug)
		}
	}
	for _, t := range topics {
		if _, err := fmt.Fprintf(out, "%-*s  %s (%s)\n", slugWidth, t.Slug, t.Title, t.Path); err != nil {
			return err
		}
	}
	return nil
}

func writeTopic(out io.Writer, topics []Topic, query string, jsonOutput bool) error {
	topic, ok := findTopic(topics, query)
	if !ok {
		suggestions := suggestTopics(topics, query, 3)
		var err error
		if len(suggestions) > 0 {
			err = management.UsageError{Err: fmt.Errorf("unknown documentation topic %q (did you mean %s? Run \"cicadel docs --list\" to see all topics)", query, formatSuggestions(suggestions))}
		} else {
			err = management.UsageError{Err: fmt.Errorf("unknown documentation topic %q (run \"cicadel docs --list\" to see all topics)", query)}
		}
		if jsonOutput {
			_ = writeJSON(out, errorJSON{Error: err.Error(), Suggestions: suggestions})
		}
		return err
	}
	if jsonOutput {
		return writeJSON(out, TopicResult{
			Slug:    topic.Slug,
			Title:   topic.Title,
			Path:    topic.Path,
			Kind:    topic.Kind,
			Content: topic.content,
		})
	}
	content := topic.content
	if !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	_, err := io.WriteString(out, content)
	return err
}

var topicAliases = map[string]string{
	"codegen":    "codegen-cookbook",
	"static":     "static-sites",
	"staticsite": "static-sites",
}

func findTopic(topics []Topic, raw string) (Topic, bool) {
	norm := strings.ToLower(strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/")))
	norm = strings.TrimPrefix(norm, "./")
	if alias, ok := topicAliases[norm]; ok {
		norm = alias
	}
	trimmedMD := strings.TrimSuffix(norm, ".md")

	// Exact slug or path matches first.
	for _, t := range topics {
		if strings.ToLower(t.Slug) == norm || strings.ToLower(t.Slug) == trimmedMD || strings.ToLower(t.Path) == norm {
			return t, true
		}
	}
	// Short alias match: e.g. "cicadel-workflow" -> "skills/cicadel-workflow", "forms" -> "reference/forms".
	var aliasMatches []Topic
	for _, t := range topics {
		if strings.TrimPrefix(strings.ToLower(t.Slug), "skills/") == norm ||
			strings.TrimPrefix(strings.ToLower(t.Slug), "reference/") == norm {
			aliasMatches = append(aliasMatches, t)
		}
	}
	if len(aliasMatches) == 1 {
		return aliasMatches[0], true
	}
	return Topic{}, false
}

func suggestTopics(topics []Topic, query string, limit int) []string {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return nil
	}
	type candidate struct {
		slug  string
		score int
	}
	var scored []candidate
	for _, t := range topics {
		slug := strings.ToLower(t.Slug)
		short := strings.TrimPrefix(strings.TrimPrefix(slug, "skills/"), "reference/")
		title := strings.ToLower(t.Title)
		dist := min(levenshtein(q, slug), levenshtein(q, short))
		score := 0
		switch {
		case strings.HasPrefix(slug, q) || strings.HasPrefix(short, q):
			score = 100 - len(short)
		case strings.Contains(slug, q) || strings.Contains(title, q):
			score = 60 - dist
		case dist <= max(2, len(q)/2):
			score = 40 - dist*5
		}
		if score > 0 {
			scored = append(scored, candidate{slug: t.Slug, score: score})
		}
	}
	sort.Slice(scored, func(i, j int) bool {
		if scored[i].score != scored[j].score {
			return scored[i].score > scored[j].score
		}
		return scored[i].slug < scored[j].slug
	})
	var out []string
	for i := 0; i < len(scored) && i < limit; i++ {
		out = append(out, scored[i].slug)
	}
	return out
}

func formatSuggestions(suggestions []string) string {
	quoted := make([]string, len(suggestions))
	for i, s := range suggestions {
		quoted[i] = fmt.Sprintf("%q", s)
	}
	return strings.Join(quoted, ", ")
}

func writeSearch(out io.Writer, topics []Topic, query string, jsonOutput bool) error {
	matches := searchTopics(topics, query, 25)
	if jsonOutput {
		if matches == nil {
			matches = []SearchMatch{}
		}
		return writeJSON(out, SearchResult{Query: query, Matches: matches})
	}
	if len(matches) == 0 {
		_, err := fmt.Fprintf(out, "No matches for %q.\n", query)
		return err
	}
	for _, m := range matches {
		heading := m.Heading
		if heading != "" {
			heading = " [" + heading + "]"
		}
		if _, err := fmt.Fprintf(out, "%s:%d (topic: %s)%s\n  %s\n", m.File, m.Line, m.Topic, heading, m.Snippet); err != nil {
			return err
		}
	}
	return nil
}

func searchTopics(topics []Topic, query string, maxTotal int) []SearchMatch {
	qLower := strings.ToLower(strings.TrimSpace(query))
	terms := strings.Fields(qLower)
	if len(terms) == 0 {
		return nil
	}
	var all []SearchMatch
	for _, t := range topics {
		lines := strings.Split(t.content, "\n")
		inFence := false
		inFrontmatter := len(lines) > 0 && strings.TrimSpace(lines[0]) == "---"
		currentHeading := t.Title
		var perTopic []SearchMatch

		for idx, rawLine := range lines {
			lineNum := idx + 1
			trimmed := strings.TrimSpace(rawLine)
			if inFrontmatter {
				if idx > 0 && trimmed == "---" {
					inFrontmatter = false
				}
				continue
			}
			if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
				inFence = !inFence
				continue
			}
			isHeading := false
			if !inFence {
				if h, ok := parseHeading(trimmed); ok {
					currentHeading = h
					isHeading = true
				}
			}
			if trimmed == "" {
				continue
			}
			lower := strings.ToLower(trimmed)
			if !containsAll(lower, terms) {
				continue
			}
			score := 10
			if strings.Contains(lower, qLower) {
				score += 20
			}
			if isHeading {
				score += 40
			}
			if strings.Contains(strings.ToLower(t.Slug), qLower) {
				score += 10
			}
			perTopic = append(perTopic, SearchMatch{
				Topic:   t.Slug,
				Title:   t.Title,
				File:    t.Path,
				Line:    lineNum,
				Heading: currentHeading,
				Snippet: truncateSnippet(trimmed, 180),
				score:   score,
			})
		}

		sort.Slice(perTopic, func(i, j int) bool {
			if perTopic[i].score != perTopic[j].score {
				return perTopic[i].score > perTopic[j].score
			}
			return perTopic[i].Line < perTopic[j].Line
		})
		if len(perTopic) > 3 {
			perTopic = perTopic[:3]
		}
		all = append(all, perTopic...)
	}

	sort.Slice(all, func(i, j int) bool {
		if all[i].score != all[j].score {
			return all[i].score > all[j].score
		}
		if all[i].Topic != all[j].Topic {
			return all[i].Topic < all[j].Topic
		}
		return all[i].Line < all[j].Line
	})
	if len(all) > maxTotal {
		all = all[:maxTotal]
	}
	return all
}

func parseHeading(line string) (string, bool) {
	hashes := 0
	for hashes < len(line) && line[hashes] == '#' {
		hashes++
	}
	if hashes == 0 || hashes > 6 || hashes >= len(line) || line[hashes] != ' ' {
		return "", false
	}
	text := strings.TrimSpace(line[hashes+1:])
	return text, text != ""
}

func containsAll(s string, terms []string) bool {
	for _, term := range terms {
		if !strings.Contains(s, term) {
			return false
		}
	}
	return true
}

func truncateSnippet(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return strings.TrimSpace(string(runes[:maxRunes-3])) + "..."
}

func writeJSON(out io.Writer, v any) error {
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func levenshtein(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	if len(ra) == 0 {
		return len(rb)
	}
	if len(rb) == 0 {
		return len(ra)
	}
	prev := make([]int, len(rb)+1)
	curr := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		curr[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			curr[j] = min(prev[j]+1, curr[j-1]+1, prev[j-1]+cost)
		}
		prev, curr = curr, prev
	}
	return prev[len(rb)]
}

package docscli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/management"
)

func TestListTopicsCheckoutAndEmbedded(t *testing.T) {
	t.Parallel()
	var diskBuf, embedBuf bytes.Buffer
	if err := RunWithOptions(t.Context(), []string{"--list", "--json"}, &diskBuf, Options{}); err != nil {
		t.Fatalf("disk --list --json: %v", err)
	}
	if err := RunWithOptions(t.Context(), []string{"--list", "--json"}, &embedBuf, Options{ForceEmbed: true}); err != nil {
		t.Fatalf("embed --list --json: %v", err)
	}

	var diskRes, embedRes ListResult
	if err := json.Unmarshal(diskBuf.Bytes(), &diskRes); err != nil {
		t.Fatalf("decode disk list: %v\n%s", err, diskBuf.String())
	}
	if err := json.Unmarshal(embedBuf.Bytes(), &embedRes); err != nil {
		t.Fatalf("decode embed list: %v\n%s", err, embedBuf.String())
	}
	if diskRes.Source != "checkout" {
		t.Fatalf("disk source = %q, want checkout", diskRes.Source)
	}
	if embedRes.Source != "embedded" {
		t.Fatalf("embed source = %q, want embedded", embedRes.Source)
	}
	if len(diskRes.Topics) != len(embedRes.Topics) {
		t.Fatalf("topic count mismatch: disk=%d embed=%d", len(diskRes.Topics), len(embedRes.Topics))
	}

	bySlug := map[string]Topic{}
	for i, topic := range diskRes.Topics {
		bySlug[topic.Slug] = topic
		if topic != embedRes.Topics[i] {
			t.Fatalf("topic[%d] mismatch: disk=%+v embed=%+v", i, topic, embedRes.Topics[i])
		}
		if topic.Slug == "" || topic.Title == "" || topic.Path == "" {
			t.Fatalf("incomplete topic entry: %+v", topic)
		}
	}

	required := []string{
		"tutorial", "api", "migrations", "component-ui", "design", "authentication",
		"api-framework", "testing", "extensions", "reference/forms",
		"skills/cicadel-workflow", "skills/cicadel-components", "skills/cicadel-installables",
	}
	for _, slug := range required {
		if _, ok := bySlug[slug]; !ok {
			t.Errorf("missing expected topic %q", slug)
		}
	}

	var textBuf bytes.Buffer
	if err := RunWithOptions(t.Context(), []string{"--list"}, &textBuf, Options{ForceEmbed: true}); err != nil {
		t.Fatalf("text --list: %v", err)
	}
	if !strings.Contains(textBuf.String(), "skills/cicadel-workflow") || !strings.Contains(textBuf.String(), "(docs/tutorial.md)") {
		t.Fatalf("unexpected text --list output:\n%s", textBuf.String())
	}
}

func TestGetTopicAndAliases(t *testing.T) {
	t.Parallel()
	cases := []struct {
		arg      string
		wantSlug string
		wantPath string
		contains string
	}{
		{"tutorial", "tutorial", "docs/tutorial.md", "# Your first application"},
		{"docs/tutorial.md", "tutorial", "docs/tutorial.md", "# Your first application"},
		{"design", "design", "docs/design.md", "# UI design guide"},
		{"docs/design.md", "design", "docs/design.md", "# UI design guide"},
		{"cicadel-workflow", "skills/cicadel-workflow", "skills/cicadel-workflow/SKILL.md", "# Cicadel application delivery workflow"},
		{"skills/cicadel-workflow", "skills/cicadel-workflow", "skills/cicadel-workflow/SKILL.md", "# Cicadel application delivery workflow"},
		{"forms", "reference/forms", "docs/reference/forms.md", "# Forms reference"},
	}
	for _, tc := range cases {
		var jsonBuf, textBuf bytes.Buffer
		if err := RunWithOptions(t.Context(), []string{tc.arg, "--json"}, &jsonBuf, Options{ForceEmbed: true}); err != nil {
			t.Fatalf("%s --json: %v", tc.arg, err)
		}
		var res TopicResult
		if err := json.Unmarshal(jsonBuf.Bytes(), &res); err != nil {
			t.Fatalf("decode %s: %v", tc.arg, err)
		}
		if res.Slug != tc.wantSlug || res.Path != tc.wantPath || !strings.Contains(res.Content, tc.contains) {
			t.Fatalf("%s got %+v", tc.arg, res)
		}

		if err := RunWithOptions(t.Context(), []string{tc.arg}, &textBuf, Options{}); err != nil {
			t.Fatalf("%s text: %v", tc.arg, err)
		}
		if !strings.Contains(textBuf.String(), tc.contains) {
			t.Fatalf("%s text missing %q", tc.arg, tc.contains)
		}
	}
}

func TestUnknownTopicSuggestions(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	err := RunWithOptions(t.Context(), []string{"tutroial", "--json"}, &buf, Options{ForceEmbed: true})
	if err == nil {
		t.Fatal("expected error for unknown topic")
	}
	var usage management.UsageError
	if !errors.As(err, &usage) {
		t.Fatalf("expected UsageError, got %T: %v", err, err)
	}
	if !strings.Contains(err.Error(), `"tutorial"`) {
		t.Fatalf("expected suggestion for tutorial, got: %v", err)
	}
	var payload errorJSON
	if e := json.Unmarshal(buf.Bytes(), &payload); e != nil {
		t.Fatalf("expected valid JSON error, got %v: %s", e, buf.String())
	}
	if len(payload.Suggestions) == 0 || payload.Suggestions[0] != "tutorial" {
		t.Fatalf("suggestions = %v, want tutorial first", payload.Suggestions)
	}
}

func TestSearchHeadingsAndSnippets(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "docs", "skills", "demo"), 0o755); err != nil {
		t.Fatal(err)
	}
	docBody := strings.Join([]string{
		"# Demo Guide",
		"",
		"## Real Section",
		"",
		"```sh",
		"# Not a heading comment",
		"echo hello",
		"```",
		"",
		"Use optimistic locking with VersionField for safe updates.",
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(dir, "docs", "demo.md"), []byte(docBody), 0o644); err != nil {
		t.Fatal(err)
	}
	skillBody := "---\nname: demo\ndescription: demo skill\n---\n\n# Demo Skill\n\n## Optimistic Locking\n\nDetails here.\n"
	if err := os.WriteFile(filepath.Join(dir, "docs", "skills", "demo", "SKILL.md"), []byte(skillBody), 0o644); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	if err := RunWithOptions(t.Context(), []string{"--search", "optimistic locking", "--json"}, &buf, Options{Dir: dir}); err != nil {
		t.Fatalf("--search --json: %v", err)
	}
	var res SearchResult
	if err := json.Unmarshal(buf.Bytes(), &res); err != nil {
		t.Fatalf("decode search: %v\n%s", err, buf.String())
	}
	if len(res.Matches) != 2 {
		t.Fatalf("matches = %+v, want 2", res.Matches)
	}
	// Heading match in skill ranks first.
	if res.Matches[0].Topic != "skills/demo" || res.Matches[0].Heading != "Optimistic Locking" || res.Matches[0].Line != 8 {
		t.Fatalf("first match = %+v", res.Matches[0])
	}
	// Body match in doc must keep enclosing "## Real Section", not fenced "# Not a heading comment".
	if res.Matches[1].Topic != "demo" || res.Matches[1].File != "docs/demo.md" || res.Matches[1].Heading != "Real Section" || res.Matches[1].Line != 10 {
		t.Fatalf("second match = %+v", res.Matches[1])
	}

	var emptyBuf bytes.Buffer
	if err := RunWithOptions(t.Context(), []string{"--search=no-such-term-xyz"}, &emptyBuf, Options{Dir: dir}); err != nil {
		t.Fatalf("empty search failed: %v", err)
	}
	if !strings.Contains(emptyBuf.String(), "No matches") {
		t.Fatalf("unexpected empty search output: %s", emptyBuf.String())
	}
}

func TestConsumerModuleResolution(t *testing.T) {
	t.Parallel()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	consumer := t.TempDir()
	gomod := "module example.com/consumer\n\ngo 1.26.12\n\nrequire github.com/cicadalabsmv/cicadel v0.6.0\n\nreplace github.com/cicadalabsmv/cicadel => " + root + "\n"
	if err := os.WriteFile(filepath.Join(consumer, "go.mod"), []byte(gomod), 0o644); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := RunWithOptions(context.Background(), []string{"--list", "--json"}, &buf, Options{WorkDir: consumer}); err != nil {
		t.Fatalf("consumer --list: %v", err)
	}
	var res ListResult
	if err := json.Unmarshal(buf.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if res.Source != "module" {
		t.Fatalf("source = %q, want module", res.Source)
	}
	if len(res.Topics) == 0 {
		t.Fatal("expected non-empty topics")
	}
}

func TestUsageErrorsAndHelp(t *testing.T) {
	t.Parallel()
	var helpBuf bytes.Buffer
	if err := RunWithOptions(t.Context(), []string{"--help"}, &helpBuf, Options{ForceEmbed: true}); err != nil {
		t.Fatalf("--help failed: %v", err)
	}
	if !strings.Contains(helpBuf.String(), "usage: cicadel docs") {
		t.Fatalf("unexpected help: %s", helpBuf.String())
	}

	for _, args := range [][]string{
		nil,
		{"--unknown"},
		{"--search"},
		{"--search="},
		{"--list", "--search", "auth"},
		{"--list", "tutorial"},
		{"a", "b"},
	} {
		var out bytes.Buffer
		err := RunWithOptions(t.Context(), args, &out, Options{ForceEmbed: true})
		var usage management.UsageError
		if !errors.As(err, &usage) {
			t.Errorf("args %v: expected UsageError, got %v", args, err)
		}
	}
}

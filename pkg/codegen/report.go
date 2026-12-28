package codegen

import (
	"encoding/json"
	"fmt"
	"go/format"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/cicadalabsmv/cicadel/pkg/uic"
	"github.com/cicadalabsmv/cicadel/pkg/workflows"
)

// FileAction describes the disposition of one planned or written file.
type FileAction struct {
	Path   string `json:"path"`
	Role   string `json:"role"`
	Action string `json:"action"` // "created", "updated", "skipped"
}

// EditHint tells an agent where to customize generated code next.
type EditHint struct {
	File        string `json:"file"`
	Section     string `json:"section"`
	Instruction string `json:"instruction"`
}

// GenerateReport is the structured handoff report returned by every codegen generator.
type GenerateReport struct {
	Generator    string       `json:"generator"`
	Target       string       `json:"target"`
	DryRun       bool         `json:"dry_run"`
	Files        []FileAction `json:"files"`
	NextCommands []string     `json:"next_commands"`
	EditGuide    []EditHint   `json:"edit_guide"`
	Notes        []string     `json:"notes,omitempty"`
}

// Format renders the report as concise human-readable text.
func (r GenerateReport) Format() string {
	var b strings.Builder
	mode := "generated"
	if r.DryRun {
		mode = "dry-run"
	}
	fmt.Fprintf(&b, "%s (%s) for %s\n", r.Generator, mode, r.Target)
	if len(r.Files) > 0 {
		b.WriteString("\nFiles:\n")
		for _, f := range r.Files {
			fmt.Fprintf(&b, "  [%s] %s (%s)\n", f.Action, f.Path, f.Role)
		}
	}
	if len(r.EditGuide) > 0 {
		b.WriteString("\nEdit guide:\n")
		for _, h := range r.EditGuide {
			fmt.Fprintf(&b, "  - %s (%s): %s\n", h.File, h.Section, h.Instruction)
		}
	}
	if len(r.NextCommands) > 0 {
		b.WriteString("\nNext commands:\n")
		for _, cmd := range r.NextCommands {
			fmt.Fprintf(&b, "  %s\n", cmd)
		}
	}
	if len(r.Notes) > 0 {
		b.WriteString("\nNotes:\n")
		for _, n := range r.Notes {
			fmt.Fprintf(&b, "  - %s\n", n)
		}
	}
	return b.String()
}

// WriteJSON encodes the report as indented JSON.
func (r GenerateReport) WriteJSON(w io.Writer) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(r)
}

type plannedFile struct {
	relPath string
	role    string
	content []byte
	isTempl bool
}

func applyPlannedFiles(root string, planned []plannedFile, dryRun, force bool) ([]FileAction, []string, error) {
	actions := make([]FileAction, 0, len(planned))
	notes := []string{}

	type resolvedFile struct {
		relPath string
		absPath string
		role    string
		content []byte
		action  string
		isTempl bool
	}

	resolved := make([]resolvedFile, 0, len(planned)*2)
	skippedTempl := map[string]bool{}

	for _, pf := range planned {
		rel := filepath.ToSlash(pf.relPath)
		abs := filepath.Join(root, filepath.FromSlash(rel))
		content := pf.content
		if strings.HasSuffix(rel, ".go") && !strings.HasSuffix(rel, "_templ.go") {
			formatted, err := format.Source(content)
			if err != nil {
				return nil, nil, fmt.Errorf("codegen: format %s: %w", rel, err)
			}
			content = formatted
		}

		_, statErr := os.Stat(abs)
		exists := statErr == nil
		if statErr != nil && !os.IsNotExist(statErr) {
			return nil, nil, statErr
		}

		action := "created"
		if exists {
			if !force {
				action = "skipped"
				notes = append(notes, fmt.Sprintf("skipped existing %s (pass --force to overwrite)", rel))
				if pf.isTempl {
					skippedTempl[rel] = true
				}
			} else {
				action = "updated"
			}
		}

		resolved = append(resolved, resolvedFile{
			relPath: rel,
			absPath: abs,
			role:    pf.role,
			content: content,
			action:  action,
			isTempl: pf.isTempl,
		})

		if pf.isTempl {
			var compiled []byte
			var err error
			genRel := strings.TrimSuffix(rel, ".templ") + "_templ.go"
			if strings.HasSuffix(rel, ".tsx") {
				compiled, err = uic.CompileTSX(rel, filepath.Base(filepath.Dir(rel)), content)
				genRel = strings.TrimSuffix(rel, ".tsx") + "_tsx_templ.go"
			} else {
				compiled, err = uic.Compile(rel, content)
			}
			if err != nil {
				return nil, nil, fmt.Errorf("codegen: compile %s: %w", rel, err)
			}
			genAbs := filepath.Join(root, filepath.FromSlash(genRel))
			genAction := action
			if skippedTempl[rel] {
				genAction = "skipped"
			} else if _, err := os.Stat(genAbs); err == nil {
				genAction = "updated"
			}
			resolved = append(resolved, resolvedFile{
				relPath: genRel,
				absPath: genAbs,
				role:    pf.role + " (compiled)",
				content: compiled,
				action:  genAction,
			})
		}
	}

	for _, rf := range resolved {
		actions = append(actions, FileAction{
			Path:   rf.relPath,
			Role:   rf.role,
			Action: rf.action,
		})
		if dryRun || rf.action == "skipped" {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(rf.absPath), 0o755); err != nil {
			return nil, nil, err
		}
		if err := writeAtomicFile(rf.absPath, rf.content); err != nil {
			return nil, nil, err
		}
	}

	return actions, notes, nil
}

func writeAtomicFile(path string, content []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".codegen-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	_, err = tmp.Write(content)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Chmod(tmpName, 0o644)
	}
	if err == nil {
		err = os.Rename(tmpName, path)
	}
	if err != nil {
		_ = os.Remove(tmpName)
	}
	return err
}

func refreshWorkflowCatalog(projectRoot string) ([]string, error) {
	catalogDir := filepath.Join(projectRoot, "agentdocs", "workflows")
	info, err := os.Stat(catalogDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	if !info.IsDir() {
		return nil, nil
	}
	res, err := workflows.Generate(workflows.GenerateOptions{Dir: projectRoot})
	if err != nil {
		return nil, fmt.Errorf("codegen: refresh agentdocs/workflows: %w", err)
	}
	var changed []string
	for _, f := range res.Files {
		switch f.Action {
		case "created", "updated", "removed":
			changed = append(changed, fmt.Sprintf("agentdocs/workflows/%s (%s)", f.Path, f.Action))
		}
	}
	if len(changed) == 0 {
		return nil, nil
	}
	return []string{"refreshed workflow catalog: " + strings.Join(changed, ", ")}, nil
}

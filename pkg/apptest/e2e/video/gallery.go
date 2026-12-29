package video

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"html/template"
	"os"
	"path/filepath"
	"strings"
)

// GenerateGallery reads manifestPath, renders a self-contained static HTML
// review gallery, writes <outDir>/index.html atomically, and returns the file path.
func GenerateGallery(manifestPath, outDir string) (string, error) {
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return "", fmt.Errorf("video: read manifest %s: %w", manifestPath, err)
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return "", fmt.Errorf("video: parse manifest %s: %w", manifestPath, err)
	}
	if strings.TrimSpace(outDir) == "" {
		outDir = filepath.Dir(manifestPath)
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return "", fmt.Errorf("video: create gallery dir: %w", err)
	}
	htmlBytes, err := RenderGalleryHTML(m)
	if err != nil {
		return "", err
	}
	indexPath := filepath.Join(outDir, "index.html")
	tmp := indexPath + ".tmp"
	if err := os.WriteFile(tmp, htmlBytes, 0o644); err != nil {
		return "", fmt.Errorf("video: write gallery temp file: %w", err)
	}
	if err := os.Rename(tmp, indexPath); err != nil {
		return "", fmt.Errorf("video: publish gallery index: %w", err)
	}
	return indexPath, nil
}

// RenderGalleryHTML renders a self-contained static HTML review gallery for manifest.
// The output has zero external CDN dependencies and escapes all embedded data safely.
func RenderGalleryHTML(manifest Manifest) ([]byte, error) {
	manifestJSON, err := json.Marshal(manifest)
	if err != nil {
		return nil, fmt.Errorf("video: marshal gallery manifest: %w", err)
	}
	// Escape '</' so embedded JSON can never close the <script> element.
	safeJSON := strings.ReplaceAll(string(manifestJSON), "</", `<\/`)

	// Keep URLs in captions as JSON data even when inspecting the raw HTML.
	safeJSON = strings.ReplaceAll(safeJSON, "://", `:\/\/`)

	totalChapters := 0
	for _, r := range manifest.Reels {
		totalChapters += len(r.Chapters)
	}
	generatedLabel := ""
	if !manifest.GeneratedAt.IsZero() {
		generatedLabel = manifest.GeneratedAt.UTC().Format("2006-01-02 15:04 UTC")
	}

	data := struct {
		ManifestJSON   template.JS
		TotalReels     int
		TotalChapters  int
		GeneratedLabel string
	}{
		ManifestJSON:   template.JS(safeJSON),
		TotalReels:     len(manifest.Reels),
		TotalChapters:  totalChapters,
		GeneratedLabel: generatedLabel,
	}

	var buf bytes.Buffer
	if err := galleryTmpl.Execute(&buf, data); err != nil {
		return nil, fmt.Errorf("video: render gallery HTML: %w", err)
	}
	return buf.Bytes(), nil
}

//go:embed gallery.html
var galleryHTML string

var galleryTmpl = template.Must(template.New("gallery").Parse(galleryHTML))

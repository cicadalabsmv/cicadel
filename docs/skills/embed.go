// Package skills embeds Cicadel's agent skill Markdown files for offline CLI lookup.
package skills

import "embed"

// FS contains the framework's agent skill definitions and references.
//
//go:embed */SKILL.md */references/*.md
var FS embed.FS

// Package docs embeds Cicadel's Markdown guides for offline CLI lookup.
package docs

import "embed"

// FS contains the framework's top-level Markdown guides and reference docs.
//
//go:embed *.md reference/*.md
var FS embed.FS

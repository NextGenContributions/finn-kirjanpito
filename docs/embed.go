// Package docs embeds the repository's documentation for the application.
package docs

import "embed"

// FS contains user-facing guides, research, and architecture decisions.
//
//go:embed *.md research/*.md adr/*.md
var FS embed.FS

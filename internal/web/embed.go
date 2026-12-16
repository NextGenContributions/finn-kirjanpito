// Package web provides the HTTP server, middleware, HTML templates, and embedded static assets.
package web

import (
	"embed"
	"io/fs"
)

//go:embed templates/*.html static/* help/en/*.md help/fi/*.md
var embeddedFS embed.FS

// HelpFS returns the embedded bilingual help articles.
func HelpFS() (fs.FS, error) { return fs.Sub(embeddedFS, "help") }

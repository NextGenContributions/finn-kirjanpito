// Package web provides the HTTP server, middleware, HTML templates, and embedded static assets.
package web

import "embed"

//go:embed templates/*.html static/* help/en/*.md help/fi/*.md
var embeddedFS embed.FS

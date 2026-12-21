// Package web holds the browser UI, embedded into the binary.
package web

import (
	"embed"
	"io/fs"
)

//go:embed static
var files embed.FS

// Static is the UI's file tree, rooted at index.html.
var Static, _ = fs.Sub(files, "static")

// Package web holds the built React interface, so that dlish is one file to deploy.
package web

import (
	"embed"
	"io/fs"
)

// The pattern takes in dist/, which `mise run build:web` makes and git ignores, and dist-missing/,
// which is always there. That second match is what lets a fresh clone compile without a web build.
//
//go:embed all:dist*
var embedded embed.FS

// Files returns the interface with index.html at its root. Without a web build it holds a single
// page that says how to make one.
//
// Everything under assets/ has a content hash in its name and may be cached for ever; index.html
// may not. Paths that are not files belong to the app's own router and should get index.html.
func Files() fs.FS {
	if built, err := fs.Sub(embedded, "dist"); err == nil {
		if _, err := fs.Stat(built, "index.html"); err == nil {
			return built
		}
	}
	missing, err := fs.Sub(embedded, "dist-missing")
	if err != nil {
		panic(err) // impossible: the name is a valid constant
	}
	return missing
}

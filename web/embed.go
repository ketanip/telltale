// Package web embeds the built UI (web/dist, from `make build-web`) into the binary.
//
// `all:dist` also embeds dist/.gitkeep, which is committed, so the package compiles on a fresh checkout
// where the UI was never built; the SPA handler (internal/server/spa.go) then answers with a short "UI not
// built" page instead of index.html. Vite recreates .gitkeep after every build (see vite.config.ts).
package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

// FS returns the built UI with dist/ as its root (index.html, assets/…).
func FS() fs.FS {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err) // dist is embedded at build time: cannot happen
	}
	return sub
}

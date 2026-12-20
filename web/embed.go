package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var rawDist embed.FS

// DistFS serves the built Svelte 5 SPA files from the embedded dist directory.
var DistFS, _ = fs.Sub(rawDist, "dist")

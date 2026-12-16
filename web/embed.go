// Package web holds the browser UI that the gateway serves: React sources in
// src, the React packages they use in third_party, and the bundle built from
// them in dist, which is committed and embedded so that building Ellie needs
// only Go. See README.md in this directory.
package web

import (
	"embed"
	"io/fs"
)

//go:generate go run ./build

//go:embed dist
var dist embed.FS

// Assets returns the built UI, with index.html at the root.
func Assets() fs.FS {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err) // dist is embedded, so this cannot fail
	}
	return sub
}

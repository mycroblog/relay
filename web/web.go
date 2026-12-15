// SPDX-License-Identifier: AGPL-3.0-only

// Package web holds the admin screen that `task web` builds into dist (ADR-0014). The result is not in the
// repository: without it, dist holds no page, and the relay says that the screen is not built.
package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

// Dist returns the files of the built screen.
func Dist() fs.FS {
	f, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err) // the name is constant
	}
	return f
}

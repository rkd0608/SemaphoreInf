//go:build console

// Package console embeds the built web console (console/dist) when sema-app is built with
// -tags console after `npm run build` (ADR-096).
package console

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

// Bundle returns the built console, rooted at dist.
func Bundle() fs.FS {
	bundle, err := fs.Sub(dist, "dist")
	if err != nil {
		return nil
	}
	return bundle
}

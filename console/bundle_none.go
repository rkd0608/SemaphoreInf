//go:build !console

// Package console embeds the built web console (console/dist) when sema-app is built with
// -tags console after `npm run build` (ADR-096).
package console

import "io/fs"

// Bundle is nil: this binary was built without the console.
func Bundle() fs.FS { return nil }

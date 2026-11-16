package webrtcclient

import "embed"

// Assets contains the shared browser transport and the CPU video fixture probe.
//
//go:embed session.mjs fixture.mjs load.mjs
var Assets embed.FS

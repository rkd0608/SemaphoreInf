//go:build console

package console

import (
	"io/fs"
	"testing"
)

// Run with -tags console after `npm run build`: the release binary carries the built console.
func TestEmbeddedBundleHasTheEntryPageAndAssets(t *testing.T) {
	bundle := Bundle()
	if bundle == nil {
		t.Fatal("no bundle")
	}
	if _, err := fs.Stat(bundle, "index.html"); err != nil {
		t.Fatalf("index.html: %v", err)
	}
	assets, err := fs.ReadDir(bundle, "assets")
	if err != nil || len(assets) == 0 {
		t.Fatalf("assets: %d %v", len(assets), err)
	}
}

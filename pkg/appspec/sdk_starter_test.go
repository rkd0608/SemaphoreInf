package appspec

import (
	"path/filepath"
	"testing"
)

// The Semafore SDK starter ships one spec per transport; both must pass hosted validation so
// `sema-app deploy` accepts them unchanged apart from the image digest.
func TestSDKStarterSpecsAreHostable(t *testing.T) {
	for _, name := range []string{"app.json", "app.webrtc.json"} {
		spec, err := Load(filepath.Join("..", "..", "sdk", "templates", "agent-starter", name))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := spec.ValidateHosted(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

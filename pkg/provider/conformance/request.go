package conformance

import (
	"encoding/json"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"os"
	"strings"
	"testing"
)

// PreparedRequest loads the model-free fixture from the caller-supplied repository path,
// pins a GPU shape, and supplies a structurally valid resolved image. No image is pulled.
func PreparedRequest(t *testing.T, path string, gpu appspec.GPU) appdir.CreateRequest {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := appspec.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	spec.GPU = gpu
	raw, err = json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	return appdir.CreateRequest{AllocationID: "fixture-0123456789abcdef", Cluster: "fixture", App: spec.Name, Spec: raw, Organization: "org_fixture", Revision: "rev_fixture", ResolvedImage: &appspec.ResolvedImage{Reference: spec.Image, ConfigDigest: "sha256:" + strings.Repeat("a", 64), Platform: appspec.ExactImagePlatform}}
}

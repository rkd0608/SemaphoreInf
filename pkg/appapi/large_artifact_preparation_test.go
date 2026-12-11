package appapi

import (
	"testing"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

func TestManagedWeightsPreserveExplicitHostedCap(t *testing.T) {
	spec := appspec.Spec{Artifacts: &appspec.ArtifactManifest{Files: []appspec.ArtifactFile{{Size: 17_545_914_364}}}}
	for _, tc := range []struct {
		cap  int64
		want bool
	}{
		{0, false}, {16 << 30, false}, {17_545_914_363, false}, {17_545_914_364, true}, {32 << 30, true},
	} {
		server := Server{managedPreparationMaxBytes: tc.cap}
		if got := server.managedWeightsFit(spec); got != tc.want {
			t.Fatalf("cap=%d got %v want %v", tc.cap, got, tc.want)
		}
	}
}

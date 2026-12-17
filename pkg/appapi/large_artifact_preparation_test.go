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

// B4 (Plan 39): the prod preparation cap (128 GiB from the bootstrap) admits Qwen3-Omni's
// 70.5 GB of BF16 weights, which the former 48 GiB cap refused.
func TestManagedWeightsAdmitQwen3OmniUnderTheRaisedCap(t *testing.T) {
	omni := appspec.Spec{Artifacts: &appspec.ArtifactManifest{Files: []appspec.ArtifactFile{{Size: 35_250_000_000}, {Size: 35_250_000_000}}}}
	for _, tc := range []struct {
		cap  int64
		want bool
	}{
		{48 << 30, false}, {128 << 30, true},
	} {
		server := Server{managedPreparationMaxBytes: tc.cap}
		if got := server.managedWeightsFit(omni); got != tc.want {
			t.Fatalf("cap=%d got %v want %v", tc.cap, got, tc.want)
		}
	}
}

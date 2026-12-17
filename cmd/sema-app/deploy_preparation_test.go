package main

import (
	"strings"
	"testing"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

func TestDeployWaitShowsWeightPreparation(t *testing.T) {
	status := func(preparation, failure string) deployedStatus {
		var out deployedStatus
		out.DesiredRevision = "rev_new"
		out.Runtime = &appdir.OrgAppRuntime{Revisions: []appdir.AppRevisionRuntime{
			{RevisionID: "rev_old", Preparation: "failed", PreparationFailure: "preparation_digest"},
			{RevisionID: "rev_new", Preparation: preparation, PreparationFailure: failure},
		}}
		return out
	}
	if got := deployProgress(status("pending", "")); len(got) != 1 || got[0] != "preparing weights: queued" {
		t.Fatalf("pending: %q", got)
	}
	if got := deployProgress(status("retrying", "preparation_download")); len(got) != 1 || !strings.Contains(got[0], "could not be read from storage") {
		t.Fatalf("retrying: %q", got)
	}
	if got := deployProgress(status("prepared", "")); len(got) != 0 {
		t.Fatalf("prepared: %q", got)
	}
	if block := deployBlock(status("preparing", "")); block != "" {
		t.Fatalf("an older revision's failure blocked the new one: %q", block)
	}
	if block := deployBlock(status("failed", "preparation_input")); !strings.Contains(block, "could not be prepared") || !strings.Contains(block, "larger than") {
		t.Fatalf("failed: %q", block)
	}
}

func TestDeployWaitShowsEachMachineUntilItsReplicaAppears(t *testing.T) {
	alloc := func(phase string, weights *appdir.WeightProgress) appdir.AppAllocationRuntime {
		return appdir.AppAllocationRuntime{AllocationID: "a", RevisionID: "rev_new", Phase: phase, Weights: weights}
	}
	cases := []struct {
		name     string
		alloc    appdir.AppAllocationRuntime
		replicas []appdir.AppReplicaRuntime
		want     []string
	}{
		{"booting", alloc("booting", nil), nil, []string{"machine booting"}},
		{"joining", alloc("running", nil), nil, []string{"machine starting"}},
		{"downloading", alloc("running", &appdir.WeightProgress{DownloadedBytes: 9_200_000_000, TotalBytes: 17_500_000_000}), nil,
			[]string{"downloading weights 9.2 of 17.5 GB (52%)"}},
		{"downloaded", alloc("running", &appdir.WeightProgress{DownloadedBytes: 5, TotalBytes: 5}), nil, []string{"weights downloaded, starting the app"}},
		{"replica takes over", alloc("running", &appdir.WeightProgress{DownloadedBytes: 5, TotalBytes: 5}),
			[]appdir.AppReplicaRuntime{{RevisionID: "rev_new", Phase: "starting", StartupPhase: "health"}}, []string{"starting: health"}},
		{"other revision", appdir.AppAllocationRuntime{RevisionID: "rev_old", Phase: "booting"}, nil, nil},
	}
	for _, tc := range cases {
		var status deployedStatus
		status.DesiredRevision = "rev_new"
		status.Runtime = &appdir.OrgAppRuntime{Allocations: []appdir.AppAllocationRuntime{tc.alloc}, Replicas: tc.replicas}
		if got := deployProgress(status); strings.Join(got, "|") != strings.Join(tc.want, "|") {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

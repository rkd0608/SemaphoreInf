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

package appdir

import (
	"context"
	"testing"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

type imageReportingDirectory struct {
	AgentDirectory
	reports []string
}

func (d *imageReportingDirectory) RecordRunningImage(_ context.Context, _ Member, replica, image string) error {
	d.reports = append(d.reports, replica+"="+image)
	return nil
}

type namedImageReplica struct {
	appcontrol.ManagedReplica
	image string
}

func (r namedImageReplica) RunningImage() string { return r.image }

func TestAgentReportsTheRunningImageBeforeReadiness(t *testing.T) {
	image := "sha256:" + "ab"
	dir := &imageReportingDirectory{}
	run := &agentRun{cfg: AgentConfig{Directory: dir}, member: Member{ID: "alloc-1", Epoch: 3}}
	ctx := t.Context()
	if err := run.reportRunningImage(ctx, "r1", namedImageReplica{image: image}, true); err != nil {
		t.Fatal(err)
	}
	if len(dir.reports) != 1 || dir.reports[0] != "r1="+image {
		t.Fatalf("reports %v", dir.reports)
	}
	// An exact-image start whose replica cannot name its image never asks for readiness.
	if err := run.reportRunningImage(ctx, "r2", namedImageReplica{}, true); err == nil {
		t.Fatal("start without a running image was allowed")
	}
	if err := run.reportRunningImage(ctx, "r3", struct{ appcontrol.ManagedReplica }{}, true); err == nil {
		t.Fatal("a replica without image reporting was allowed for an exact image")
	}
	// A recycle of a replica without an exact image reports nothing.
	if err := run.reportRunningImage(ctx, "r4", namedImageReplica{}, false); err != nil || len(dir.reports) != 1 {
		t.Fatalf("recycle without image: %v %v", err, dir.reports)
	}
	// A directory that does not check images (the local store) is not asked.
	plain := &agentRun{cfg: AgentConfig{Directory: struct{ AgentDirectory }{}}}
	if err := plain.reportRunningImage(ctx, "r5", namedImageReplica{}, true); err != nil {
		t.Fatalf("plain directory: %v", err)
	}
}

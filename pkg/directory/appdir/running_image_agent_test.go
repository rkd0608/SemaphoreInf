package appdir

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/appspec"
)

type imageReportingDirectory struct {
	AgentDirectory
	reports []string
}

type startupBudgetDirectory struct {
	AgentDirectory
	spec  []byte
	ready bool
}

func (d *startupBudgetDirectory) ClaimSlot(context.Context, Member, SlotClaim) (AppRecord, Replica, bool, error) {
	return AppRecord{Spec: d.spec}, Replica{ID: "r1"}, true, nil
}

func (d *startupBudgetDirectory) Transition(_ context.Context, _ Member, _, _, to string) error {
	d.ready = to == StateReady
	return nil
}

type startupBudgetReplica struct {
	appcontrol.ManagedReplica
	started func(context.Context) error
}

func (r startupBudgetReplica) Start(ctx context.Context) error { return r.started(ctx) }
func (r startupBudgetReplica) Ready() bool                     { return true }

func TestAgentSharesTheConfiguredStartupBudgetWithImagePull(t *testing.T) {
	raw, err := os.ReadFile("../../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	spec, err := appspec.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	spec.Health.StartupTimeoutS = 600
	raw, err = json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	dir := &startupBudgetDirectory{spec: raw}
	var pullDeadline time.Time
	run := &agentRun{
		cfg: AgentConfig{
			Directory: dir, Slots: []Slot{{}}, SlotPort: func(int) int { return 8080 },
			Logger: slog.Default(),
			Pull: func(ctx context.Context, _ AppRecord, _ appspec.Spec) error {
				var ok bool
				pullDeadline, ok = ctx.Deadline()
				if !ok || time.Until(pullDeadline) < 9*time.Minute {
					t.Fatalf("image pull did not get the configured startup deadline: %v", pullDeadline)
				}
				return nil
			},
			NewReplica: func(context.Context, int, appspec.Spec) (appcontrol.ManagedReplica, error) {
				return startupBudgetReplica{started: func(ctx context.Context) error {
					if deadline, ok := ctx.Deadline(); !ok || !deadline.Equal(pullDeadline) {
						t.Fatalf("app startup did not share the image pull deadline: %v", deadline)
					}
					return nil
				}}, nil
			},
		},
		slots: make([]agentSlot, 1),
	}
	run.fillSlot(t.Context(), 0, Replica{})
	if !dir.ready {
		t.Fatal("the image pull and startup did not reach readiness")
	}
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

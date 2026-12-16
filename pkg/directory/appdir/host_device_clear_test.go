package appdir

import (
	"errors"
	"slices"
	"testing"
)

// Plan 38 M7: an operator returns a quarantined GPU to service only once nothing holds it; the
// host confirms; a fault reported meanwhile quarantines it again; every step is audited.
func TestPgOperatorReturnsAQuarantinedGPUToService(t *testing.T) {
	f, host, _, _ := enrollHostFixtureWith(t, 2, meshTopology(8, "NV18"))
	a, err := f.allocate()
	if err != nil || a.State != AllocRunning {
		t.Fatal(a, err)
	}
	assignment := f.assignment(t, a.ID)
	bad := assignment.Devices[1]
	epoch := assignment.HostEpoch
	report := func() error {
		return f.s.ReportHostDeviceFaults(f.ctx, host.Member, f.host.ID, epoch, []HostDeviceFault{{UUID: bad, Reason: "xid_79"}})
	}
	if err := report(); err != nil {
		t.Fatal(err)
	}
	clear := func(operator, reason string) (HostDeviceHealth, error) {
		return f.s.RequestHostDeviceClear(f.ctx, f.host.ID, bad, operator, reason)
	}
	if _, err := clear("rakshit", "GPU reset and diagnostics passed"); !errors.Is(err, ErrStateConflict) {
		t.Fatal("a GPU still held by its failed worker was cleared", err)
	}

	if err := f.s.RequestHostAssignmentRelease(f.ctx, f.alloc.member, assignment); err != nil {
		t.Fatal(err)
	}
	proof := HostCleanupResult{ContainerGone: true, AncillaryGone: true, NoGPUProcesses: true, GPUBaseline: true, ContainerName: assignment.ContainerName, Devices: slices.Clone(assignment.Devices), FaultedDevices: []string{bad}}
	if err := f.s.ConfirmHostAssignmentReleased(f.ctx, host.Member, assignment, proof); err != nil {
		t.Fatal(err)
	}

	for _, c := range []struct{ operator, reason string }{{"", "ok"}, {"bad name", "ok"}, {"rakshit", " "}, {"rakshit", "line\nbreak"}} {
		if _, err := clear(c.operator, c.reason); !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid clear accepted", c, err)
		}
	}
	if _, err := f.s.RequestHostDeviceClear(f.ctx, f.host.ID, "GPU-ffffffff-1234-1234-1234-123456789abc", "rakshit", "ok"); !errors.Is(err, ErrNotFound) {
		t.Fatal("unknown GPU", err)
	}
	if _, err := f.s.RequestHostDeviceClear(f.ctx, f.host.ID, assignment.Devices[0], "rakshit", "ok"); !errors.Is(err, ErrStateConflict) {
		t.Fatal("a healthy GPU was cleared", err)
	}

	ctx, requestID := WithOrgAuditRequest(f.ctx)
	asked, err := f.s.RequestHostDeviceClear(ctx, f.host.ID, bad, "rakshit", "GPU reset and diagnostics passed")
	if err != nil || asked.Health != "clearing" || len(asked.Events) != 2 {
		t.Fatal(asked, err)
	}
	if e := asked.Events[1]; e.Event != "clear_requested" || e.Actor != "operator:rakshit" || e.RequestID != requestID || e.Reason != "GPU reset and diagnostics passed" {
		t.Fatal("clear request audit", e)
	}
	if e := asked.Events[0]; e.Event != "quarantined" || e.Reason != "xid_79" || e.Actor != "host:"+f.host.ID {
		t.Fatal("quarantine audit", e)
	}
	if again, err := clear("someone-else", "again"); err != nil || again.Health != "clearing" || len(again.Events) != 3 || again.Events[2].Actor != "operator:someone-else" {
		t.Fatal("asking again while clearing changed something or went unrecorded", again, err)
	}
	if _, err := f.s.pool.Exec(f.ctx, `DELETE FROM app_host_device_events WHERE gpu_uuid=$1`, bad); err == nil {
		t.Fatal("the GPU audit trail was deleted")
	}

	// A clearing GPU is still out of service.
	usage, err := f.s.HostPoolUsage(f.ctx, f.alloc.member, f.host.Pool, f.org)
	if err != nil || usage.QuarantinedGPUs != 1 || usage.ReadyFreeGPUs != 7 {
		t.Fatal("capacity counted a clearing GPU as free", usage, err)
	}
	next, err := f.allocate()
	if err != nil || slices.Contains(f.assignment(t, next.ID).Devices, bad) {
		t.Fatal("a clearing GPU was reserved", next, err)
	}

	listed, err := f.s.HostDeviceClears(f.ctx, host.Member, f.host.ID, epoch)
	if err != nil || !slices.Equal(listed, []string{bad}) {
		t.Fatal("host clears", listed, err)
	}
	if _, err := f.s.HostDeviceClears(f.ctx, host.Member, f.host.ID, epoch+1); !errors.Is(err, ErrFenced) {
		t.Fatal("stale epoch read clears", err)
	}
	for _, refused := range [][]string{{}, {bad, bad}, {"not-a-gpu"}} {
		if _, err := f.s.ConfirmHostDeviceClears(f.ctx, host.Member, f.host.ID, epoch, refused); !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid confirm accepted", refused, err)
		}
	}

	// A fault reported before the host confirms quarantines the GPU again; the late confirm
	// returns nothing to service.
	if err := report(); err != nil {
		t.Fatal(err)
	}
	if done, err := f.s.ConfirmHostDeviceClears(f.ctx, host.Member, f.host.ID, epoch, []string{bad}); err != nil || len(done) != 0 {
		t.Fatal("a re-faulted GPU was returned to service", done, err)
	}
	unhealthy, err := f.s.UnhealthyHostDevices(f.ctx)
	if err != nil || len(unhealthy) != 1 || unhealthy[0].Health != "quarantined" || len(unhealthy[0].Events) != 4 || unhealthy[0].Events[3].Event != "quarantined" {
		t.Fatal("after a fault during clearing", unhealthy, err)
	}

	if _, err := clear("rakshit", "replaced the riser"); err != nil {
		t.Fatal(err)
	}
	done, err := f.s.ConfirmHostDeviceClears(f.ctx, host.Member, f.host.ID, epoch, []string{bad})
	if err != nil || !slices.Equal(done, []string{bad}) {
		t.Fatal("confirm", done, err)
	}
	var health, reason string
	if err := f.s.pool.QueryRow(f.ctx, `SELECT health,health_reason FROM app_host_devices WHERE gpu_uuid=$1`, bad).Scan(&health, &reason); err != nil || health != "healthy" || reason != "" {
		t.Fatal("device after confirm", health, reason, err)
	}
	var last, actor string
	if err := f.s.pool.QueryRow(f.ctx, `SELECT event,actor FROM app_host_device_events WHERE gpu_uuid=$1 ORDER BY event_id DESC LIMIT 1`, bad).Scan(&last, &actor); err != nil || last != "cleared" || actor != "host:"+f.host.ID {
		t.Fatal("confirm audit", last, actor, err)
	}
	if unhealthy, err := f.s.UnhealthyHostDevices(f.ctx); err != nil || len(unhealthy) != 0 {
		t.Fatal("still listed", unhealthy, err)
	}
	if usage, err := f.s.HostPoolUsage(f.ctx, f.alloc.member, f.host.Pool, f.org); err != nil || usage.QuarantinedGPUs != 0 {
		t.Fatal("capacity after return", usage, err)
	}
}

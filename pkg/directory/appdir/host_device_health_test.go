package appdir

import (
	"errors"
	"slices"
	"testing"
	"time"
)

// Plan 38 M4: one faulted GPU of a 2-GPU set fails the whole replica with a clear reason,
// quarantines that GPU, releases the rest of the set only after verified cleanup, and never
// reserves the faulted GPU again.
func TestPgOneFaultyGPUFailsTheWholeSetAndStaysOut(t *testing.T) {
	f, host, _, _ := enrollHostFixtureWith(t, 2, meshTopology(8, "NV18"))
	a, err := f.allocate()
	if err != nil || a.State != AllocRunning {
		t.Fatal(a, err)
	}
	assignment := f.assignment(t, a.ID)
	if len(assignment.Devices) != 2 {
		t.Fatal(assignment)
	}
	f.ready(a.ID, "replica-fault")
	gw, err := f.s.Join(f.ctx, KindGateway, "fault-gateway", "127.0.0.1", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	f.exec(`INSERT INTO app_sessions (session_id,tenant_id,app,replica_id,generation,gateway_id,gateway_epoch,state,admitted_at,started_at)
VALUES ('fault-session','t',$1,'replica-fault',1,$2,$3,'connected',now()-interval '2 minutes',now()-interval '1 minute')`, fleetApp, gw.ID, gw.Epoch)
	f.exec(`UPDATE app_replicas SET held=1 WHERE replica_id='replica-fault'`)

	bad, good := assignment.Devices[1], assignment.Devices[0]
	report := func(faults ...HostDeviceFault) error {
		return f.s.ReportHostDeviceFaults(f.ctx, host.Member, f.host.ID, assignment.HostEpoch, faults)
	}
	for _, refused := range [][]HostDeviceFault{
		{},
		{{UUID: "GPU-ffffffff-1234-1234-1234-123456789abc", Reason: "xid_79"}},
		{{UUID: bad, Reason: "Bad Reason"}},
		{{UUID: bad, Reason: "xid_79"}, {UUID: bad, Reason: "lost"}},
	} {
		if err := report(refused...); !errors.Is(err, ErrInvalid) {
			t.Fatal("refused report accepted", refused, err)
		}
	}
	if err := f.s.ReportHostDeviceFaults(f.ctx, host.Member, f.host.ID, assignment.HostEpoch+1, []HostDeviceFault{{UUID: bad, Reason: "xid_79"}}); !errors.Is(err, ErrFenced) {
		t.Fatal("stale epoch reported a fault", err)
	}
	for i := 0; i < 2; i++ { // a repeated report changes nothing
		if err := report(HostDeviceFault{UUID: bad, Reason: "xid_79"}); err != nil {
			t.Fatal(err)
		}
	}

	var sessionState, endReason, replicaState, releaseReason, health, healthReason string
	var held int
	var releaseRequested bool
	if err := f.s.pool.QueryRow(f.ctx, `SELECT state,end_reason FROM app_sessions WHERE session_id='fault-session'`).Scan(&sessionState, &endReason); err != nil || sessionState != "ended" || endReason != "gpu_fault" {
		t.Fatal("session", sessionState, endReason, err)
	}
	if err := f.s.pool.QueryRow(f.ctx, `SELECT state,held FROM app_replicas WHERE replica_id='replica-fault'`).Scan(&replicaState, &held); err != nil || replicaState != "lost" || held != 0 {
		t.Fatal("replica", replicaState, held, err)
	}
	if err := f.s.pool.QueryRow(f.ctx, `SELECT release_requested_at IS NOT NULL,release_reason FROM app_allocations WHERE allocation_id=$1`, a.ID).Scan(&releaseRequested, &releaseReason); err != nil || !releaseRequested || releaseReason != ReleaseGPUFault {
		t.Fatal("allocation", releaseRequested, releaseReason, err)
	}
	if err := f.s.pool.QueryRow(f.ctx, `SELECT health,health_reason FROM app_host_devices WHERE gpu_uuid=$1`, bad).Scan(&health, &healthReason); err != nil || health != "quarantined" || healthReason != "xid_79" {
		t.Fatal("device", health, healthReason, err)
	}
	var reserved int
	if err := f.s.pool.QueryRow(f.ctx, `SELECT count(*) FROM app_host_devices WHERE allocation_id=$1`, a.ID).Scan(&reserved); err != nil || reserved != 2 {
		t.Fatal("the set was freed before verified cleanup", reserved, err)
	}
	// Plan 38 M7: the console shows the worker's whole set, the bad GPU quarantined with its
	// reason and the healthy one still held until cleanup.
	shown, err := f.s.ConsoleWorker(f.ctx, f.key, f.org, fleetApp, a.ID)
	if err != nil || len(shown.Devices) != 2 {
		t.Fatal("console worker devices", shown.Devices, err)
	}
	for _, d := range shown.Devices {
		if d.UUID == bad && (d.Health != "quarantined" || d.Reason != "xid_79" || d.ChangedAt == nil) {
			t.Fatal("faulted GPU shown as", d)
		}
		if d.UUID != bad && (d.Health != "healthy" || d.Reason != "") {
			t.Fatal("healthy GPU shown as", d)
		}
	}

	_, retiring, err := f.alloc.releasable(f.ctx, time.Minute)
	if err != nil || !slices.Contains(retiring, allocationRetirement{a.ID, ReleaseOperator}) {
		t.Fatal("the scaler does not retire the failed worker", retiring, err)
	}

	// The controller releases the marked worker; the host proves cleanup. Only a quarantined
	// device may be excused from the idle baseline.
	if err := f.s.RequestHostAssignmentRelease(f.ctx, f.alloc.member, assignment); err != nil {
		t.Fatal(err)
	}
	proof := HostCleanupResult{ContainerGone: true, AncillaryGone: true, NoGPUProcesses: true, GPUBaseline: true, ContainerName: assignment.ContainerName, Devices: slices.Clone(assignment.Devices)}
	wrong := proof
	wrong.FaultedDevices = []string{good}
	if err := f.s.ConfirmHostAssignmentReleased(f.ctx, host.Member, assignment, wrong); !errors.Is(err, ErrStateConflict) {
		t.Fatal("a healthy device was excused from cleanup", err)
	}
	proof.FaultedDevices = []string{bad}
	if err := f.s.ConfirmHostAssignmentReleased(f.ctx, host.Member, assignment, proof); err != nil {
		t.Fatal(err)
	}
	var free, quarantined int
	if err := f.s.pool.QueryRow(f.ctx, `SELECT count(*) FILTER (WHERE allocation_id IS NULL AND health='healthy'),count(*) FILTER (WHERE health='quarantined') FROM app_host_devices WHERE host_id=$1`, f.host.ID).Scan(&free, &quarantined); err != nil || free != 7 || quarantined != 1 {
		t.Fatal("after release", free, quarantined, err)
	}

	usage, err := f.s.HostPoolUsage(f.ctx, f.alloc.member, f.host.Pool, f.org)
	if err != nil || usage.GPUs != 8 || usage.AssignedGPUs != 0 || usage.QuarantinedGPUs != 1 || usage.ReadyFreeGPUs != 7 {
		t.Fatal("capacity counted the quarantined GPU", usage, err)
	}

	// Seven healthy GPUs hold three 2-GPU sets, none with the quarantined GPU.
	for i := 0; i < 3; i++ {
		next, err := f.allocate()
		if err != nil || next.State != AllocRunning {
			t.Fatal(i, next, err)
		}
		if slices.Contains(f.assignment(t, next.ID).Devices, bad) {
			t.Fatal("the quarantined GPU was reserved again")
		}
	}
	var badAllocation *string
	if err := f.s.pool.QueryRow(f.ctx, `SELECT count(*) FILTER (WHERE allocation_id IS NULL AND health='healthy') FROM app_host_devices WHERE host_id=$1`, f.host.ID).Scan(&free); err != nil || free != 1 {
		t.Fatal("healthy GPUs left", free, err)
	}
	if err := f.s.pool.QueryRow(f.ctx, `SELECT allocation_id FROM app_host_devices WHERE gpu_uuid=$1`, bad).Scan(&badAllocation); err != nil || badAllocation != nil {
		t.Fatal("the quarantined GPU was reserved", badAllocation, err)
	}
}

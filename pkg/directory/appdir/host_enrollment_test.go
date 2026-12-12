package appdir

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func enrollHostFixture(t *testing.T) (*hostFixture, HostCredential, HostChallenge, HostInventory) {
	t.Helper()
	f := newHostFixtureWith(t, false)
	public, _, _ := ed25519.GenerateKey(nil)
	report := HostInventory{LaunchConfigSHA256: f.host.LaunchConfigSHA256, GPUType: f.host.GPUType, AgentSHA256: f.host.AgentSHA256, RuntimeProfileSHA256: f.host.RuntimeProfileSHA256, Resources: f.host.Resources, Devices: []string{}, IdleMemoryMiB: map[string]int{}}
	for i := 0; i < 8; i++ {
		report.Devices = append(report.Devices, fmt.Sprintf("GPU-%08x-1234-1234-1234-123456789abc", i))
		report.IdleMemoryMiB[report.Devices[len(report.Devices)-1]] = 0
	}
	target, err := f.s.HostClaimTarget(f.ctx, f.host.ID, base64.RawURLEncoding.EncodeToString(public), report)
	if err != nil {
		t.Fatal(err)
	}
	q, err := f.s.NewHostChallenge(f.ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	credential, err := f.s.RedeemHostChallenge(f.ctx, q, HostIdentity{Ref: q.Ref, Profile: q.Profile, Placement: q.Placement, PrivateHost: "10.0.0.8"}, report, newOrgID(HostTokenPrefix), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	f.agent = credential.Member
	return f, credential, q, report
}

func TestPgHostEnrollmentScopesReplayPinsAndRole(t *testing.T) {
	f, credential, q, report := enrollHostFixture(t)
	m, epoch, err := f.s.HostForToken(f.ctx, credential.Token)
	if err != nil || m.Kind != KindHost || epoch != q.HostEpoch {
		t.Fatal(m, epoch, err)
	}
	identity := HostIdentity{q.Ref, q.Profile, q.Placement, "10.0.0.8"}
	retry, err := f.s.RedeemHostChallenge(f.ctx, q, identity, report, credential.Token, time.Minute)
	if err != nil || retry.Member.Epoch != m.Epoch {
		t.Fatal("lost reply retry", retry, err)
	}
	if _, err := f.s.RedeemHostChallenge(f.ctx, q, identity, report, newOrgID(HostTokenPrefix), time.Minute); !errors.Is(err, ErrUnauthorized) {
		t.Fatal("replay changed credential", err)
	}
	for _, token := range []string{newOrgID("aw_"), newOrgID("ae_"), strings.Repeat("x", 67)} {
		if _, _, err := f.s.HostForToken(f.ctx, token); err == nil {
			t.Fatal("wrong token role accepted")
		}
	}
	if _, err := f.s.PreparedWorkerForToken(f.ctx, credential.Token); !errors.Is(err, ErrUnauthorized) {
		t.Fatal("host credential became allocation", err)
	}
	report.Devices[0] = "GPU-ffffffff-1234-1234-1234-123456789abc"
	if _, err := f.s.RedeemHostChallenge(f.ctx, q, identity, report, credential.Token, time.Minute); err == nil {
		t.Fatal("changed signed inventory accepted")
	}
}

func TestPgHostDelegationPreservesAllocationIdentityAndExpiresWithParent(t *testing.T) {
	f, host, _, _ := enrollHostFixture(t)
	allocation, err := f.allocate()
	if err != nil || allocation.State != AllocRunning {
		t.Fatal(allocation, err)
	}
	a := f.assignment(t, allocation.ID)
	commands, err := f.s.HostCommands(f.ctx, host.Token)
	if err != nil || len(commands) != 1 {
		t.Fatal(commands, err)
	}
	plan, err := f.s.HostAssignmentPlan(f.ctx, host.Token, allocation.ID, a.Epoch)
	if err != nil || plan.SpecSHA256 != allocation.SpecSHA256 || plan.PrivateHost != "10.0.0.8" {
		t.Fatal(plan, err)
	}
	workerToken := newOrgID("aw_")
	credential, err := f.s.DelegateHostAssignment(f.ctx, host.Token, allocation.ID, a.Epoch, workerToken)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := f.s.JoinPreparedWorker(f.ctx, allocation.ID, credential.Token, plan.PrivateHost, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if worker.Member.Kind != KindAgent || worker.Member.ID != allocation.ID || worker.Member.ID == host.Member.ID {
		t.Fatal("identity shared", worker)
	}
	if _, err := f.s.NewWorkerChallenge(f.ctx, allocation.ID, "ignored"); !errors.Is(err, ErrUnauthorized) {
		t.Fatal("shared allocation independently re-enrolled", err)
	}
	if _, _, err := f.s.HostForToken(f.ctx, credential.Token); !errors.Is(err, ErrUnauthorized) {
		t.Fatal("allocation credential became host", err)
	}
	if _, err := f.s.DelegateHostAssignment(f.ctx, host.Token, allocation.ID, a.Epoch, workerToken); err != nil {
		t.Fatal("stable delegation retry", err)
	}
	if _, err := f.s.DelegateHostAssignment(f.ctx, host.Token, allocation.ID, a.Epoch, newOrgID("aw_")); err == nil {
		t.Fatal("live token replaced")
	}
	if _, err := f.s.pool.Exec(f.ctx, `UPDATE app_members SET expires_at=clock_timestamp()-interval '1 second' WHERE member_id=$1`, host.Member.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.s.PreparedWorkerEpochLive(f.ctx, allocation.ID, worker.Member.Epoch); !errors.Is(err, ErrFenced) {
		t.Fatal("parent expiry did not fence allocation", err)
	}
	if _, err := f.s.PreparedWorkerForToken(f.ctx, worker.AgentToken); !errors.Is(err, ErrFenced) {
		t.Fatal("parent expiry did not fence epoch token", err)
	}
	if err := f.s.RenewHost(f.ctx, host.Token, time.Minute); err == nil {
		t.Fatal("expired host revived")
	}
}

func TestPgHostHealthyWorkloadSurvivesControllerRestartButOldWriterIsFenced(t *testing.T) {
	f, host, _, _ := enrollHostFixture(t)
	allocation, err := f.allocate()
	if err != nil {
		t.Fatal(err)
	}
	a := f.assignment(t, allocation.ID)
	credential, err := f.s.DelegateHostAssignment(f.ctx, host.Token, allocation.ID, a.Epoch, newOrgID("aw_"))
	if err != nil {
		t.Fatal(err)
	}
	worker, err := f.s.JoinPreparedWorker(f.ctx, allocation.ID, credential.Token, host.PrivateHost, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	next, err := f.s.Join(f.ctx, KindController, f.alloc.member.ID, "c1", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.PreparedWorkerEpochLive(f.ctx, allocation.ID, worker.Member.Epoch); err != nil {
		t.Fatal("controller restart killed healthy data plane", err)
	}
	if err := f.s.RenewHost(f.ctx, host.Token, time.Minute); err != nil {
		t.Fatal("controller restart blocked host lease renewal", err)
	}
	if _, err := f.s.HostCommands(f.ctx, host.Token); !errors.Is(err, ErrUnavailable) {
		t.Fatal("new dispatch before controller adoption", err)
	}
	if err := f.s.AdoptHealthyHostOwner(f.ctx, next, f.host.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.s.RecordHostAssignmentStarted(f.ctx, host.Member, a); err != nil {
		t.Fatal(err)
	}
	if err := f.s.RequestHostAssignmentRelease(f.ctx, f.alloc.member, a); !errors.Is(err, ErrFenced) {
		t.Fatal("old controller write accepted", err)
	}
	if err := f.s.RequestHostAssignmentRelease(f.ctx, next, a); err != nil {
		t.Fatal("new controller could not drain", err)
	}
}

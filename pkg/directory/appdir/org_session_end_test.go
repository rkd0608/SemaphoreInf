package appdir

import (
	"context"
	"errors"
	"testing"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

func TestPgOrgEndUnattachedWebRTC(t *testing.T) {
	ctx := t.Context()
	relays := &recordingRelays{failRevokes: 1}
	f := newWebRTCFixture(t, ctx, "webrtc", relays)
	session, err := f.a.CreateWebRTCSession(ctx, f.grant(t, ctx), f.app)
	if err != nil {
		t.Fatal(err)
	}
	end := func(phase string) OrgSessionEnd {
		t.Helper()
		receipt, err := f.s.RequestOrgSessionEnd(ctx, f.owner, f.org, f.app, session.SessionID)
		if err != nil || receipt.Phase != phase || receipt.RequestedAt == nil {
			t.Fatalf("expected %s receipt: %+v %v", phase, receipt, err)
		}
		return receipt
	}
	end("ending")
	if _, err := f.b.AttachWebRTC(ctx, session.AttachTicket, f.app, session.SessionID); !errors.Is(err, appcontrol.ErrSessionGrant) {
		t.Fatalf("attachment after end request: %v", err)
	}
	if got := f.settlement(t, ctx, session.SessionID); got.held != 1 || got.started {
		t.Fatalf("released the unclaimed hold before the window closed: %+v", got)
	}
	if _, err := f.s.pool.Exec(ctx, `UPDATE app_webrtc_attachments SET attach_deadline=now() WHERE session_id=$1`, session.SessionID); err != nil {
		t.Fatal(err)
	}
	member, _ := f.b.current()
	if err := f.s.sweepAbandonedGrants(ctx, member); err != nil {
		t.Fatal(err)
	}
	if err := f.b.reconcileRelays(ctx); err == nil {
		t.Fatal("expected relay revocation failure")
	}
	if receipt := end("ending"); receipt.EndedAt == nil {
		t.Fatal("settlement timestamp missing during relay cleanup")
	}
	if err := f.b.reconcileRelays(ctx); err != nil {
		t.Fatal(err)
	}
	// An unattached session records no usage, so its receipt has no settled minutes.
	if receipt := end("ended"); receipt.EndReason != appcontrol.EndedByOrg || receipt.SessionMinutes != nil {
		t.Fatalf("terminal receipt: %+v", receipt)
	}
	if got := f.settlement(t, ctx, session.SessionID); got.held != 0 || got.started || got.usage != 0 {
		t.Fatalf("unattached session settlement: %+v", got)
	}
}

func TestPgOrgEndRetriesAfterTransportClosed(t *testing.T) {
	ctx := t.Context()
	f := newWebRTCFixture(t, ctx, "websocket", nil)
	lease, err := f.a.AcquireGrant(ctx, f.grant(t, ctx), f.app)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.a.Connected(ctx, lease); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.RequestOrgSessionEnd(ctx, f.owner, f.org, f.app, lease.SessionID); err != nil {
		t.Fatal(err)
	}
	refused, cancel := context.WithCancel(ctx)
	cancel()
	if err := f.a.Release(refused, lease, appcontrol.EndedByOrg, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted release: %v", err)
	}
	if got := f.settlement(t, ctx, lease.SessionID); got.held != 1 || got.usage != 0 {
		t.Fatalf("interrupted release settled partially: %+v", got)
	}
	f.a.retryReleases(ctx)
	f.a.retryReleases(ctx)
	if got := f.settlement(t, ctx, lease.SessionID); got.held != 0 || got.usage != 1 || got.reason != appcontrol.EndedByOrg {
		t.Fatalf("release did not settle exactly once: %+v", got)
	}
	// Once settled, the end receipt carries the recorded minutes.
	var recorded float64
	if err := f.s.pool.QueryRow(ctx, "SELECT session_minutes FROM app_usage WHERE session_id=$1", lease.SessionID).Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	receipt, err := f.s.RequestOrgSessionEnd(ctx, f.owner, f.org, f.app, lease.SessionID)
	if err != nil || receipt.SessionMinutes == nil || *receipt.SessionMinutes != recorded {
		t.Fatalf("settled receipt %+v, want %v minutes (%v)", receipt, recorded, err)
	}
}

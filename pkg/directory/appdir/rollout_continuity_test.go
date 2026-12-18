package appdir

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	appproxy "github.com/semaphoreinf/platform/pkg/gateway"
	"github.com/semaphoreinf/platform/pkg/ingress"
	"github.com/semaphoreinf/platform/pkg/sessionclient"
)

type rolloutTestTLS struct{ peers sync.Map }

func (c *rolloutTestTLS) TLSConfig(identity string) *tls.Config {
	peer, _ := c.peers.Load(identity)
	config, _ := peer.(*tls.Config)
	return config
}

// This proves live session pinning through both transitions with PostgreSQL, the real
// scaler and gateway, and three TLS Echo peers. Provider allocation and enrollment
// are fixture-driven, so the test does not require a container daemon or cloud.
func TestPgPreparedFleetKeepsOneWebSocketThroughPromotionAndRollback(t *testing.T) {
	f := newPreparedFleet(t)
	ctx, cancel := context.WithTimeout(f.ctx, 30*time.Second)
	defer cancel()
	if err := f.s.Migrate(ctx, "../../../infra/migrations/0017_app_session_grants.sql", "../../../infra/migrations/0108_realtime_grants.sql",
		"../../../infra/migrations/0023_app_session_duration_policy.sql"); err != nil {
		t.Fatal(err)
	}
	app, err := f.s.OrgApp(ctx, f.key, f.org, fleetApp)
	if err != nil {
		t.Fatal(err)
	}
	issuance, err := f.s.IssueOrgAppSessionKey(ctx, f.key, f.org, fleetApp, "rollout continuity", 600)
	if err != nil {
		t.Fatal(err)
	}
	tlsPeers := &rolloutTestTLS{}
	ready := func(revision, label string) string {
		t.Helper()
		ids := f.open()[revision]
		if len(ids) != 1 {
			t.Fatalf("wanted one allocation for %q, got %v", revision, ids)
		}
		allocation, replica := ids[0], "rollout-"+label
		member := f.ready(allocation, replica)
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			conn, err := websocket.Accept(w, req, nil)
			if err != nil {
				return
			}
			defer func() { _ = conn.CloseNow() }()
			for {
				kind, data, err := conn.Read(req.Context())
				if err != nil || conn.Write(req.Context(), kind, append([]byte(label+":"), data...)) != nil {
					return
				}
			}
		}))
		t.Cleanup(server.Close)
		tlsPeers.peers.Store(ingress.WorkerIdentity(allocation, member.Epoch),
			server.Client().Transport.(*http.Transport).TLSClientConfig)
		f.exec(`UPDATE app_replicas SET endpoint=$2, gateway_path_generation=generation WHERE replica_id=$1`,
			replica, server.URL+"/echo")
		return replica
	}
	f.scale(ScaleReport{Allocated: 1})
	replicaA := ready(app.ActiveRevision, "original")
	authority, err := NewGateway(ctx, GatewayConfig{
		Store: f.s, ID: "continuous-rollout", TTL: time.Minute, SessionGrants: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := appproxy.NewAppProxy(appproxy.AppProxyConfig{
		Authority: authority, Authenticator: authority, GrantAuthority: authority, Ingress: tlsPeers,
	})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(proxy)
	defer server.Close()
	dial := func() (*websocket.Conn, string) {
		t.Helper()
		grant, err := f.s.IssueSessionGrant(ctx, issuance.Token, f.org, fleetApp, 600)
		if err != nil {
			t.Fatal(err)
		}
		conn, id, err := sessionclient.DialWebSocket(ctx,
			"ws"+strings.TrimPrefix(server.URL, "http")+"/v1/apps/"+fleetApp+"/sessions", grant.Token)
		if err != nil || id == "" {
			t.Fatalf("open rollout session: %q %v", id, err)
		}
		t.Cleanup(func() { _ = conn.CloseNow() })
		return conn, id
	}
	exchange := func(conn *websocket.Conn, worker, message string) {
		t.Helper()
		if err := conn.Write(ctx, websocket.MessageText, []byte(message)); err != nil {
			t.Fatal(err)
		}
		_, response, err := conn.Read(ctx)
		if err != nil || string(response) != worker+":"+message {
			t.Fatalf("response %q, wanted peer %q: %v", response, worker, err)
		}
	}
	promote := func(op OrgDeployment) time.Time {
		t.Helper()
		if _, err := f.s.PromoteOrgDeployment(ctx, f.key, f.org, fleetApp, op.ID); err != nil {
			t.Fatal(err)
		}
		return time.Now().UTC()
	}
	start := time.Now().UTC().Truncate(time.Microsecond)
	connA, idA := dial()
	exchange(connA, "original", "before promotion")
	opB := f.stage("promote-b")
	f.scale(ScaleReport{CandidateAllocated: 1})
	replicaB := ready(opB.RevisionID, "candidate")
	promotedAt := promote(opB)
	exchange(connA, "original", "after promotion")
	connB, idB := dial()
	exchange(connB, "candidate", "new session after promotion")

	back, err := f.s.StageOrgRollback(ctx, f.key, f.org, fleetApp, "restore-a", app.ActiveRevision)
	if err != nil {
		t.Fatal(err)
	}
	f.prepare(back.RevisionID)
	f.scale(ScaleReport{CandidateAllocated: 1})
	replicaC := ready(back.RevisionID, "restored")
	rolledBackAt := promote(back)
	exchange(connA, "original", "same session after rollback")
	exchange(connB, "candidate", "candidate session after rollback")
	connC, idC := dial()
	exchange(connC, "restored", "new session after rollback")
	for _, conn := range []*websocket.Conn{connA, connB, connC} {
		if err := conn.Close(websocket.StatusNormalClosure, ""); err != nil {
			t.Fatal(err)
		}
	}
	var usage OrgUsageReport
	for {
		usage, err = f.s.OrgUsageWindow(ctx, f.key, f.org, fleetApp, start,
			time.Now().UTC().Truncate(time.Microsecond).Add(time.Microsecond))
		if err != nil {
			t.Fatal(err)
		}
		if len(usage.Sessions) == 3 {
			break
		}
		if len(usage.Sessions) > 3 {
			t.Fatalf("expected exactly three settled sessions, got %+v", usage)
		}
		time.Sleep(10 * time.Millisecond)
	}
	record := map[string]any{"promoted_at": promotedAt, "rolled_back_at": rolledBackAt}
	for _, want := range []struct{ role, id, revision, replica string }{
		{"original", idA, app.ActiveRevision, replicaA},
		{"candidate", idB, opB.RevisionID, replicaB},
		{"restored", idC, back.RevisionID, replicaC},
	} {
		for _, row := range usage.Sessions {
			if row.SessionID == want.id && row.Revision == want.revision && row.ReplicaID == want.replica {
				record[want.role] = row
			}
		}
		if _, ok := record[want.role]; !ok {
			t.Fatalf("settled usage did not match the %s WebSocket's original pin: %+v", want.role, usage)
		}
	}
	f.scale(ScaleReport{ReleasedStale: 2})
	if open := f.open(); len(open) != 1 || len(open[back.RevisionID]) != 1 {
		t.Fatalf("stale workers were not released once both long-lived sessions closed: %v", open)
	}
	writeResult(t, "continuous-rollout-pins", record)
}

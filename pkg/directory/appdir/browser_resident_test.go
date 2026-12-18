package appdir

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/agent"
	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/gateway"
)

func startResidentMediaReplica(t *testing.T, ctx context.Context, spec appspec.Spec) (int, int) {
	t.Helper()
	port, udp := freeTCPPort(t), freeUDPPortFor(t)
	replica, err := agent.NewAppReplica(spec, agent.AppReplicaOptions{
		HostPort: port, Labels: map[string]string{"semaphore.verification": mediaLabel},
		ICE: &agent.ICEBinding{AdvertisedAddress: "127.0.0.1", HostUDPPort: udp},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closing, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := replica.Close(closing); err != nil {
			t.Errorf("close fixture: %v", err)
		}
	})
	if err := replica.Start(ctx); err != nil || !replica.Ready() {
		t.Fatalf("start fixture: %v", err)
	}
	return port, udp
}

func TestPgBrowserWebRTCResidentReattach(t *testing.T) {
	if os.Getenv("SEMA_TEST_BROWSER") != "1" || os.Getenv("SEMA_TEST_DOCKER") != "1" {
		t.Skip("set SEMA_TEST_BROWSER=1 and SEMA_TEST_DOCKER=1 for browser acceptance")
	}
	ctx, stop := context.WithTimeout(t.Context(), 2*time.Minute)
	defer stop()
	image := buildMediaFixture(t)
	spec := mediaSpec(t, image, 15)
	spec.Session.ResidentReconnect = true
	spec.Recycle = "restart_after_session"
	hostPort, hostUDP := startResidentMediaReplica(t, ctx, spec)
	next := spec
	next.Session.IdleTimeoutS++
	nextPort, nextUDP := startResidentMediaReplica(t, ctx, next)
	targets, client := ingressForPorts(t, hostPort, nextPort)
	s, org, issuer, owner := mediaOrg(t, ctx, spec)
	member, err := s.Join(ctx, KindAgent, "resident-media-agent", "loopback", 3*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	dir := LocalRolloutDirectory{Store: s, App: spec.Name}
	register := func(id string, port, udp int, ingress testWorkerIngress) int64 {
		t.Helper()
		_, _, ok, err := dir.ClaimSlot(ctx, member, SlotClaim{ReplicaID: id, Host: "127.0.0.1", Port: port, ICEPort: udp})
		if err != nil || !ok {
			t.Fatalf("claim %s: %t %v", id, ok, err)
		}
		if err := dir.Transition(ctx, member, id, StateStarting, StateReady); err != nil {
			t.Fatal(err)
		}
		endpoint := strings.TrimSuffix(ingress.endpoint, "/echo") + spec.Path
		var generation int64
		if err := s.pool.QueryRow(ctx, `
UPDATE app_replicas SET endpoint=$2,ingress_identity=$3
WHERE replica_id=$1 RETURNING generation`, id, endpoint, ingress.identity).Scan(&generation); err != nil {
			t.Fatal(err)
		}
		return generation
	}
	const originalID = "resident-media"
	const candidateID = "resident-media-candidate"
	generation := register(originalID, hostPort, hostUDP, targets[0])
	raw, err := json.Marshal(next)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := next.Digest()
	if err != nil {
		t.Fatal(err)
	}
	operation, err := s.StageOrgDeployment(ctx, owner, org, spec.Name, "resident-rollout", raw, digest, nil)
	if err != nil {
		t.Fatal(err)
	}
	register(candidateID, nextPort, nextUDP, targets[1])

	relay, control := mediaRelay(t)
	page, results := mediaPage(t, func(ctx context.Context) (string, error) {
		grant, err := s.IssueSessionGrant(ctx, issuer, org, spec.Name, 90)
		return grant.Token, err
	}, func(ctx context.Context, id string) (OrgSessionEnd, error) {
		return s.RequestOrgSessionEnd(ctx, owner, org, spec.Name, id)
	})
	dropConn := make(chan net.Conn, 1)
	start := func(id string, fault bool) (*Gateway, string) {
		t.Helper()
		g, err := NewGateway(ctx, GatewayConfig{
			Store: s, ID: id, TTL: time.Minute, Tick: 50 * time.Millisecond,
			QueueTimeout: 100 * time.Millisecond, SessionGrants: true, Relays: TURNRelays{Relays: []RelayControl{control}}, Ingress: client,
		})
		if err != nil {
			t.Fatal(err)
		}
		proxy, err := gateway.NewAppProxy(gateway.AppProxyConfig{
			Authority: g, Authenticator: g, GrantAuthority: g,
			WebRTC: g, Ingress: client, AllowedOrigins: []string{page.URL},
		})
		if err != nil {
			t.Fatal(err)
		}
		handler := http.Handler(proxy)
		if fault {
			mux := http.NewServeMux()
			mux.Handle("/", proxy)
			mux.HandleFunc("POST /drop/{session}", func(w http.ResponseWriter, r *http.Request) {
				select {
				case c := <-dropConn:
					_ = c.Close()
				default:
					http.Error(w, "signaling unavailable", http.StatusConflict)
					return
				}
				wait, cancel := context.WithTimeout(r.Context(), 5*time.Second)
				defer cancel()
				session := r.PathValue("session")
				for wait.Err() == nil {
					var detached bool
					var held int
					err := s.pool.QueryRow(wait, `
SELECT s.detached_until IS NOT NULL, r.held
FROM app_sessions s JOIN app_replicas r USING (replica_id) WHERE s.session_id=$1`, session).Scan(&detached, &held)
					if err == nil && detached && held == 1 {
						stats, ok := relay.Stats(session)
						if !ok || !stats.Closed || stats.PeerBytesIn == 0 || stats.PeerBytesOut == 0 {
							http.Error(w, "old relay closure unconfirmed", http.StatusConflict)
							return
						}
						current, alive := g.current()
						if !alive || !errors.Is(s.releaseAttachment(wait, current, session, 1, "stale_release", true), ErrFenced) {
							http.Error(w, "detached session accepted stale release", http.StatusConflict)
							return
						}
						if _, err := s.PromoteOrgDeployment(wait, owner, org, spec.Name, operation.ID); err != nil {
							t.Errorf("promote candidate while detached: %v", err)
							http.Error(w, "promotion failed", http.StatusConflict)
							return
						}
						if err := dir.Transition(wait, member, originalID, StateReady, StateDraining); err != nil {
							t.Errorf("drain old generation: %v", err)
							http.Error(w, "drain failed", http.StatusConflict)
							return
						}
						if err := dir.BeginRetirement(wait, member, originalID); !errors.Is(err, ErrStateConflict) {
							t.Errorf("old generation retirement was not fenced: %v", err)
							http.Error(w, "detached worker was retireable", http.StatusConflict)
							return
						}
						w.Header().Set("Access-Control-Allow-Origin", page.URL)
						w.WriteHeader(http.StatusNoContent)
						return
					}
					time.Sleep(25 * time.Millisecond)
				}
				http.Error(w, "detach not confirmed", http.StatusGatewayTimeout)
			})
			handler = mux
		}
		server := httptest.NewUnstartedServer(handler)
		if fault {
			server.Config.ConnState = func(conn net.Conn, state http.ConnState) {
				if state == http.StateHijacked {
					select {
					case dropConn <- conn:
					default:
					}
				}
			}
		}
		server.Start()
		run, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); _ = g.Run(run) }()
		t.Cleanup(func() {
			cancel()
			<-done
			closing, stop := context.WithTimeout(context.Background(), 5*time.Second)
			defer stop()
			_ = proxy.Close(closing)
			server.Close()
		})
		return g, server.URL
	}
	_, first := start("resident-media-a", true)
	_, second := start("resident-media-b", false)
	probes, cancelProbes := context.WithTimeout(ctx, 5*time.Second)
	defer cancelProbes()
	for {
		var ready int
		if err := s.pool.QueryRow(probes, `SELECT count(*) FROM app_replicas
WHERE replica_id IN ($1,$2) AND gateway_path_generation=generation`, originalID, candidateID).Scan(&ready); err != nil {
			t.Fatalf("probe both worker routes: %v", err)
		}
		if ready == 2 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	chrome := os.Getenv("SEMA_TEST_CHROME")
	if chrome == "" {
		chrome = "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"
	}
	fragment := url.Values{"gateway": {first}, "resume_gateway": {second}, "app": {spec.Name}}
	report := runChrome(t, ctx, chrome, page.URL+"/#"+fragment.Encode(), results)
	t.Logf("resident browser report: %+v", report)
	if !report.OK || report.Session != report.Replacement || report.FirstColor != "red" || report.SecondColor != "blue" ||
		!slices.Equal(report.ResumeStatuses, []int{409, 401, 410}) || report.Path == nil || report.Path.RelayProtocol != "udp" ||
		report.Path.RemoteAddress != "127.0.0.1:"+strconv.Itoa(hostUDP) ||
		report.FreshPath == nil || report.FreshPath.RemoteAddress != "127.0.0.1:"+strconv.Itoa(nextUDP) {
		t.Fatalf("resident media could not resume: %+v", report)
	}
	var relayID, reason, gatewayID, replicaID string
	var epoch, settledGeneration int64
	var held, usage int
	if err := s.pool.QueryRow(ctx, `
SELECT wa.relay_id, s.end_reason, s.gateway_id, s.replica_id, s.attachment_epoch, s.generation, r.held,
       (SELECT count(*) FROM app_usage WHERE session_id=s.session_id)
FROM app_sessions s JOIN app_webrtc_attachments wa USING (session_id)
JOIN app_replicas r USING (replica_id)
WHERE s.session_id=$1 AND wa.relay_revoked_at IS NOT NULL`, report.Session).
		Scan(&relayID, &reason, &gatewayID, &replicaID, &epoch, &settledGeneration, &held, &usage); err != nil {
		t.Fatal(err)
	}
	stats, ok := relay.Stats(relayID)
	if !ok || !stats.Closed || stats.PeerBytesIn == 0 || stats.PeerBytesOut == 0 || relayID == report.Session ||
		epoch != 2 || settledGeneration != generation || usage != 1 || held != 0 ||
		reason != appcontrol.EndedByOrg || gatewayID != "resident-media-b" || replicaID != originalID {
		t.Fatalf("settlement: relay=%+v epoch=%d generation=%d usage=%d held=%d reason=%s gateway=%s",
			stats, epoch, settledGeneration, usage, held, reason, gatewayID)
	}
	var freshRevision, freshReplica string
	if err := s.pool.QueryRow(ctx, `
SELECT org_revision_id, replica_id FROM app_sessions WHERE session_id=$1`, report.FreshSession).
		Scan(&freshRevision, &freshReplica); err != nil || freshRevision != operation.RevisionID || freshReplica != candidateID {
		t.Fatalf("fresh admission after promotion: revision=%s replica=%s err=%v", freshRevision, freshReplica, err)
	}
	if err := dir.BeginRetirement(ctx, member, originalID); err != nil {
		t.Fatalf("old worker did not become retireable after settlement: %v", err)
	}
}

package appdir

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/gateway"
	"github.com/semaphoreinf/platform/pkg/sessionclient"
)

type residentFixtureState struct {
	value   string
	epoch   int64
	phase   string
	done    chan struct{}
	outputs []string
}

type residentFixtureRuntime struct {
	mu              sync.Mutex
	sessions        map[string]*residentFixtureState
	corruptDetach   bool
	appliedEndCount int
	playback        bool
	lastPlayback    appcontrol.ResidentReceipt
}

func (f *residentFixtureRuntime) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/health":
		w.WriteHeader(http.StatusOK)
	case appcontrol.ResidentControlPath:
		f.control(w, r)
	case "/echo":
		f.serveAttachment(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (f *residentFixtureRuntime) control(w http.ResponseWriter, r *http.Request) {
	var cmd appcontrol.ResidentCommand
	if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&cmd) != nil ||
		!appcontrol.ValidSessionID(cmd.SessionID) || cmd.AttachmentEpoch < 1 {
		http.Error(w, "invalid command", http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	current := f.sessions[cmd.SessionID]
	if cmd.Action == appcontrol.ResidentStart && cmd.AttachmentEpoch == 1 && current == nil {
		current = &residentFixtureState{epoch: cmd.AttachmentEpoch, phase: "attached"}
		f.sessions[cmd.SessionID] = current
	}
	if current == nil {
		f.mu.Unlock()
		http.NotFound(w, r)
		return
	}
	// An ACK proves the old copy loop has already stopped updating state.
	done := current.done
	f.mu.Unlock()
	if cmd.Action != appcontrol.ResidentStart && done != nil {
		select {
		case <-done:
		case <-r.Context().Done():
			return
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if cmd.Action != appcontrol.ResidentResume && cmd.AttachmentEpoch != current.epoch {
		http.Error(w, "stale attachment", http.StatusConflict)
		return
	}
	receipt := appcontrol.ResidentReceipt{ResidentCommand: cmd}
	switch cmd.Action {
	case appcontrol.ResidentStart:
		if current.phase != "attached" {
			http.Error(w, "already retired", http.StatusConflict)
			return
		}
	case appcontrol.ResidentResume:
		if current.phase != "detached" || cmd.AttachmentEpoch != current.epoch+1 {
			http.Error(w, "replacement unavailable", http.StatusConflict)
			return
		}
		current.phase, current.epoch, current.done = "attached", cmd.AttachmentEpoch, nil
	case appcontrol.ResidentDetach:
		if current.phase == "ended" {
			http.Error(w, "attachment already ended", http.StatusConflict)
			return
		}
		current.phase = "detached"
		if f.playback {
			generated := uint64(len(current.outputs))
			if cmd.Playback == nil || cmd.Playback.PlayedThrough > generated {
				http.Error(w, "playback boundary required", http.StatusConflict)
				return
			}
			receipt.GeneratedThrough = &generated
			f.lastPlayback = receipt
			current.value = strings.Join(current.outputs[:cmd.Playback.PlayedThrough], "/")
			current.outputs = nil
		}
		if f.corruptDetach {
			if f.playback {
				receipt.GeneratedThrough = nil
			} else {
				receipt.AttachmentEpoch++
			}
		}
	case appcontrol.ResidentEnd:
		if current.phase != "ended" {
			current.phase = "ended"
			current.value = ""
			f.appliedEndCount++
		}
	default:
		http.Error(w, "unknown command", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(receipt)
}

func (f *residentFixtureRuntime) serveAttachment(w http.ResponseWriter, r *http.Request) {
	id := r.Header.Get(appcontrol.ResidentSessionHeader)
	epoch, err := strconv.ParseInt(r.Header.Get(appcontrol.ResidentEpochHeader), 10, 64)
	if !appcontrol.ValidSessionID(id) || err != nil ||
		r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
		http.Error(w, "resident binding required", http.StatusForbidden)
		return
	}
	f.mu.Lock()
	s := f.sessions[id]
	if s == nil || s.epoch != epoch || s.phase != "attached" || s.done != nil {
		f.mu.Unlock()
		http.Error(w, "attachment unavailable", http.StatusConflict)
		return
	}
	s.done = make(chan struct{})
	f.mu.Unlock()
	defer close(s.done)
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer func() { _ = conn.CloseNow() }()
	for {
		kind, data, err := conn.Read(r.Context())
		if err != nil {
			return
		}
		f.mu.Lock()
		if f.playback && string(data) == "generate" {
			s.outputs = []string{"played", "unplayed", "pending"}
			f.mu.Unlock()
			for i, text := range []string{"played", "unplayed"} {
				frame := fmt.Appendf(nil, `{"type":"playback.output","attachment_epoch":%d,"seq":%d,"text":%q}`, epoch, i+1, text)
				if conn.Write(r.Context(), websocket.MessageText, frame) != nil {
					return
				}
			}
			continue
		}
		if input, ok := strings.CutPrefix(string(data), "set:"); ok {
			s.value = input
		} else if followup, ok := strings.CutPrefix(string(data), "add:"); ok {
			s.value += followup
		}
		value := s.value
		f.mu.Unlock()
		if conn.Write(r.Context(), kind, []byte("value:"+value)) != nil {
			return
		}
	}
}

func TestPgResidentWebSocketDetachAndSettlement(t *testing.T) {
	for _, tc := range []struct {
		name        string
		badACK      bool
		expire      bool
		resume      bool
		workerLost  bool
		gatewayLost bool
		playback    bool
	}{
		{name: "authorized end on a different gateway after original epoch changes"},
		{name: "grace is bounded by the original maximum duration", expire: true},
		{name: "mismatched runtime receipt ends instead of retaining", badACK: true},
		{name: "one cross-gateway reconnect resumes worker state", resume: true},
		{name: "worker epoch change makes detached state unavailable", workerLost: true},
		{name: "gateway epoch change before detach settles resident state", gatewayLost: true},
		{name: "playback boundary keeps only the acknowledged prefix", resume: true, playback: true},
		{name: "missing generation frontier refuses playback detach", badACK: true, playback: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			s := newOrgRolloutTestStore(t)
			if err := s.Migrate(ctx, "../../../infra/migrations/0027_app_artifact_preparation.sql", "../../../infra/migrations/0103_artifact_preparation_attempts.sql", "../../../infra/migrations/0104_allocation_weight_progress.sql"); err != nil {
				t.Fatal(err)
			}
			owner, _, err := s.IssueLocalIdentity(ctx, "resident-owner", "resident-owner@example.test")
			if err != nil {
				t.Fatal(err)
			}
			org, err := s.CreateOrganization(ctx, owner, "resident")
			if err != nil {
				t.Fatal(err)
			}
			spec, _ := echoSpecAs(t, "websocket", nil)
			spec.Recycle, spec.SessionsPerReplica, spec.Session.ResidentReconnect = "restart_after_session", 1, true
			spec.Session.PlaybackAccounting = tc.playback
			raw, err := json.Marshal(spec)
			if err != nil {
				t.Fatal(err)
			}
			digest, err := spec.Digest()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.DeployOrgApp(ctx, owner, org.ID, spec.Name, raw, digest, nil); err != nil {
				t.Fatal(err)
			}
			issuer, err := s.IssueOrgAppSessionKey(ctx, owner, org.ID, spec.Name, "resident issuer", 60)
			if err != nil {
				t.Fatal(err)
			}
			runtime := &residentFixtureRuntime{sessions: map[string]*residentFixtureState{}, corruptDetach: tc.badACK, playback: tc.playback}
			endpoint, ingressClient, identity := ingressFixture(t, runtime)
			agent, err := s.Join(ctx, KindAgent, "resident-agent", "loopback", time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			dir := LocalRolloutDirectory{Store: s, App: spec.Name}
			_, replica, ok, err := dir.ClaimSlot(ctx, agent, SlotClaim{ReplicaID: "resident-worker", Host: "127.0.0.1", Port: 9090})
			if err != nil || !ok {
				t.Fatalf("claim: %t %v", ok, err)
			}
			if err := dir.Transition(ctx, agent, replica.ID, StateStarting, StateReady); err != nil {
				t.Fatal(err)
			}
			if _, err := s.pool.Exec(ctx, `UPDATE app_replicas SET endpoint=$2,ingress_identity=$3,gateway_path_generation=generation WHERE replica_id=$1`,
				replica.ID, endpoint, identity); err != nil {
				t.Fatal(err)
			}
			var pinnedGeneration int64
			if err := s.pool.QueryRow(ctx, "SELECT generation FROM app_replicas WHERE replica_id=$1", replica.ID).Scan(&pinnedGeneration); err != nil {
				t.Fatal(err)
			}
			a, err := NewGateway(ctx, GatewayConfig{
				Store: s, ID: "resident-a", TTL: time.Minute, Tick: 25 * time.Millisecond,
				SessionGrants: true, Ingress: ingressClient, QueueTimeout: 60 * time.Millisecond,
			})
			if err != nil {
				t.Fatal(err)
			}
			proxy, err := gateway.NewAppProxy(gateway.AppProxyConfig{Authority: a, Authenticator: a, GrantAuthority: a, Ingress: ingressClient})
			if err != nil {
				t.Fatal(err)
			}
			httpGateway := httptest.NewServer(proxy)
			defer httpGateway.Close()
			mint := func(maxSeconds int) string {
				t.Helper()
				grant, err := s.IssueSessionGrant(ctx, issuer.Token, org.ID, spec.Name, maxSeconds)
				if err != nil {
					t.Fatal(err)
				}
				return grant.Token
			}
			duration := 90
			if tc.expire {
				duration = 3
			}
			dataPath := "/v1/apps/" + spec.Name + "/sessions"
			dial := func(server, route, token string) (*websocket.Conn, *http.Response, error) {
				conn, response, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server, "http")+route,
					&websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + token}}})
				if err != nil && response != nil && response.Body != nil {
					_ = response.Body.Close()
				}
				return conn, response, err
			}
			conn, credential, err := sessionclient.DialResidentWebSocket(ctx, "ws"+strings.TrimPrefix(httpGateway.URL, "http")+dataPath, mint(duration))
			if err != nil {
				t.Fatal(err)
			}
			sessionID, resumeGrant := credential.SessionID, credential.Grant
			resumePath := dataPath + "/" + sessionID + "/resume"
			if _, reply, err := dial(httpGateway.URL, resumePath, resumeGrant); err == nil || reply == nil || reply.StatusCode != http.StatusConflict {
				t.Fatal("resume accepted before original attachment detached")
			}
			defer func() { _ = conn.CloseNow() }()
			retained := "retained-input"
			if tc.playback {
				retained = "played"
				acknowledgeFixturePlayback(t, ctx, conn)
			} else {
				if err := conn.Write(ctx, websocket.MessageText, []byte("set:"+retained)); err != nil {
					t.Fatal(err)
				}
				if _, data, err := conn.Read(ctx); err != nil || string(data) != "value:"+retained {
					t.Fatalf("stateful worker reply %q: %v", data, err)
				}
			}
			if tc.gatewayLost {
				if _, err := s.Join(ctx, KindGateway, "resident-a", "loopback", time.Minute); err != nil {
					t.Fatal(err)
				}
				b, err := NewGateway(ctx, GatewayConfig{
					Store: s, ID: "resident-b", TTL: time.Minute,
					SessionGrants: true, Ingress: ingressClient,
				})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := b.ResumeResident(ctx, spec.Name, sessionID, resumeGrant); !errors.Is(err, appcontrol.ErrResidentStateLost) {
					t.Fatalf("unconfirmed detach allowed resume: %v", err)
				}
				var held int
				var phase string
				if err := s.pool.QueryRow(ctx, "SELECT held,state FROM app_replicas WHERE replica_id=$1", replica.ID).
					Scan(&held, &phase); err != nil || held != 0 || phase != StateDraining {
					t.Fatalf("gateway loss did not drain and release the hold: %d %s %v", held, phase, err)
				}
				usage, err := s.UsageRows(ctx)
				if err != nil || len(usage) != 1 || usage[0].SessionID != sessionID || usage[0].Reason != "gateway_lost" {
					t.Fatalf("gateway loss settlement: %+v %v", usage, err)
				}
				return
			}
			if err := conn.CloseNow(); err != nil {
				t.Fatal(err)
			}

			var detached, expires, ended *time.Time
			var held int
			var phase, reason string
			var generation, attachmentEpoch int64
			read := func() {
				t.Helper()
				if err := s.pool.QueryRow(ctx, `
SELECT s.detached_until, s.resident_expires_at, s.ended_at, COALESCE(s.end_reason,''), r.held, r.state, r.generation, s.attachment_epoch
FROM app_sessions s JOIN app_replicas r USING (replica_id) WHERE s.session_id=$1`, sessionID).
					Scan(&detached, &expires, &ended, &reason, &held, &phase, &generation, &attachmentEpoch); err != nil {
					t.Fatal(err)
				}
			}
			wait := func(condition func() bool) {
				t.Helper()
				for {
					read()
					if condition() {
						return
					}
					select {
					case <-ctx.Done():
						t.Fatalf("session state did not converge, held=%d phase=%s reason=%s", held, phase, reason)
					case <-time.After(15 * time.Millisecond):
					}
				}
			}
			wantReason := appcontrol.ResidentDetachFailed
			wantPhase := StateDraining
			wantRuntimeEnd := 1
			var wantEnd time.Time
			if !tc.badACK {
				wait(func() bool { return detached != nil })
				if ended != nil || held != 1 || generation != pinnedGeneration || attachmentEpoch != 1 {
					t.Fatalf("detach did not retain one slot and the original generation: held=%d generation=%d epoch=%d ended=%v", held, generation, attachmentEpoch, ended)
				}
				runtime.mu.Lock()
				workerPhase, value := runtime.sessions[sessionID].phase, runtime.sessions[sessionID].value
				playback := runtime.lastPlayback
				runtime.mu.Unlock()
				if workerPhase != "detached" || value != retained {
					t.Fatalf("resident worker state: %s %q", workerPhase, value)
				}
				if tc.playback && (playback.Playback == nil || playback.Playback.AcceptedThrough != 2 ||
					playback.Playback.PlayedThrough != 1 || playback.GeneratedThrough == nil || *playback.GeneratedThrough != 3) {
					t.Fatalf("incorrect playback boundary: %+v", playback)
				}
				if !tc.expire && (time.Until(*detached) <= 25*time.Second || time.Until(*detached) > residentGrace) {
					t.Fatal("long session did not receive the bounded reconnect window")
				}
				view, err := s.OrgAppRuntimeStatus(ctx, owner, org.ID, spec.Name)
				if err != nil || view.Runtime == nil || view.Runtime.DetachedSessions != 1 ||
					view.Runtime.NextReconnectDeadline == nil || !view.Runtime.NextReconnectDeadline.Equal(*detached) || view.AvailableSlots != 0 {
					t.Fatalf("runtime did not expose detached hold: %+v %v", view, err)
				}
				if _, err := a.AcquireGrant(ctx, mint(duration), spec.Name); !errors.Is(err, appcontrol.ErrCapacity) {
					t.Fatalf("detached slot admitted new demand: %v", err)
				}
				if _, err := s.Join(ctx, KindGateway, "resident-a", "loopback", time.Minute); err != nil {
					t.Fatal(err)
				}
				read()
				if detached == nil || ended != nil || held != 1 {
					t.Fatal("confirmed detach did not survive gateway epoch change")
				}
				rows, err := s.UsageRows(ctx)
				if err != nil || len(rows) != 0 {
					t.Fatalf("usage settled during the grace window: %+v %v", rows, err)
				}
				if tc.expire {
					if expires == nil || !detached.Equal(*expires) {
						t.Fatalf("grace %v exceeds lifetime %v", detached, expires)
					}
					wantReason, wantEnd = "max_duration", *expires
				} else if tc.workerLost {
					if _, err := s.Join(ctx, KindAgent, agent.ID, "loopback", time.Minute); err != nil {
						t.Fatal(err)
					}
					wantReason, wantPhase, wantRuntimeEnd = "replica_lost", StateLost, 0
				} else if !tc.resume {
					receipt, err := s.RequestOrgSessionEnd(ctx, owner, org.ID, spec.Name, sessionID)
					if err != nil || receipt.Phase != "ending" || receipt.RequestedAt == nil {
						t.Fatalf("end request: %+v %v", receipt, err)
					}
					wantReason, wantEnd = appcontrol.EndedByOrg, *receipt.RequestedAt
				}
				b, err := NewGateway(ctx, GatewayConfig{
					Store: s, ID: "resident-b", TTL: time.Minute, Tick: 25 * time.Millisecond,
					SessionGrants: true, Ingress: ingressClient,
				})
				if err != nil {
					t.Fatal(err)
				}
				done := make(chan struct{})
				go func() { defer close(done); _ = b.Run(ctx) }()
				defer func() { cancel(); <-done }()
				var server *httptest.Server
				if tc.resume || tc.expire || tc.workerLost {
					resuming, err := gateway.NewAppProxy(gateway.AppProxyConfig{Authority: b, Authenticator: b, GrantAuthority: b, Ingress: ingressClient})
					if err != nil {
						t.Fatal(err)
					}
					server = httptest.NewServer(resuming)
					defer server.Close()
				}
				if tc.resume {
					if _, err := s.SetOrgAppTraffic(ctx, owner, org.ID, spec.Name, "pause"); err != nil {
						t.Fatal(err)
					}
					if _, err := b.AcquireGrant(ctx, mint(duration), spec.Name); !errors.Is(err, appcontrol.ErrAppPaused) {
						t.Fatalf("paused app admitted a fresh session: %v", err)
					}
					type result struct {
						conn       *websocket.Conn
						credential sessionclient.ResumeCredential
						err        error
					}
					results := make(chan result, 2)
					for range 2 {
						go func() {
							c, credential, err := sessionclient.ResumeResidentWebSocket(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+dataPath, credential)
							results <- result{c, credential, err}
						}()
					}
					var winner result
					for range 2 {
						answer := <-results
						if answer.conn != nil {
							defer func() { _ = answer.conn.CloseNow() }()
							if winner.conn != nil {
								t.Fatal("two attachments claimed one resume grant")
							}
							winner = answer
						} else {
							var status sessionclient.UpgradeError
							if !errors.As(answer.err, &status) || status.Status != http.StatusUnauthorized {
								t.Fatalf("unexpected losing attempt: %v", answer.err)
							}
						}
					}
					if winner.conn == nil || winner.credential.SessionID != sessionID || winner.credential.Grant == resumeGrant {
						t.Fatal("resume did not return the original identity and a rotated grant")
					}
					if err := s.releaseAttachment(ctx, b.member, sessionID, 1, "stale", true); !errors.Is(err, ErrFenced) {
						t.Fatalf("previous epoch settled the replacement: %v", err)
					}
					old := appcontrol.Lease{
						SessionID: sessionID, Endpoint: endpoint, AttachmentEpoch: 1,
						Ingress: &appcontrol.IngressTarget{Identity: identity, Replica: replica.ID, Generation: pinnedGeneration},
					}
					if err := a.residentCommand(ctx, old, appcontrol.ResidentEnd); err == nil {
						t.Fatal("runtime applied stale lifecycle command")
					}
					if err := winner.conn.Write(ctx, websocket.MessageText, []byte("add:/followup")); err != nil {
						t.Fatal(err)
					}
					if _, payload, err := winner.conn.Read(ctx); err != nil || string(payload) != "value:"+retained+"/followup" {
						t.Fatalf("fresh output did not depend on retained input: %q %v", payload, err)
					}
					read()
					if detached != nil || ended != nil || held != 1 || generation != pinnedGeneration || attachmentEpoch != 2 {
						t.Fatalf("replacement displaced the pinned state: held=%d generation=%d attachment=%d", held, generation, attachmentEpoch)
					}
					if err := winner.conn.Close(websocket.StatusNormalClosure, ""); err != nil {
						t.Fatal(err)
					}
					wantReason = "closed"
				}
				if tc.expire || tc.workerLost {
					wait(func() bool { return ended != nil })
					if _, reply, err := dial(server.URL, resumePath, resumeGrant); err == nil || reply == nil || reply.StatusCode != http.StatusGone {
						t.Fatal("expired session failed to report unavailable state")
					}
				}
			}
			wait(func() bool { return ended != nil })
			if held != 0 || phase != wantPhase || reason != wantReason || (!wantEnd.IsZero() && !ended.Equal(wantEnd)) {
				t.Fatalf("terminal settlement held=%d phase=%s reason=%s ended=%v want=%v", held, phase, reason, ended, wantEnd)
			}
			usage, err := s.UsageRows(ctx)
			if err != nil || len(usage) != 1 || usage[0].SessionID != sessionID || usage[0].Reason != wantReason {
				t.Fatalf("usage %+v %v", usage, err)
			}
			runtime.mu.Lock()
			endCount := runtime.appliedEndCount
			runtime.mu.Unlock()
			if endCount != wantRuntimeEnd {
				t.Fatalf("runtime applied end %d times", endCount)
			}
		})
	}
}

func acknowledgeFixturePlayback(t *testing.T, ctx context.Context, conn *websocket.Conn) {
	t.Helper()
	write := func(message string) {
		t.Helper()
		if err := conn.Write(ctx, websocket.MessageText, []byte(message)); err != nil {
			t.Fatal(err)
		}
	}
	write("generate")
	for _, want := range []string{"played", "unplayed"} {
		var output struct {
			Text string `json:"text"`
		}
		_, raw, err := conn.Read(ctx)
		if err != nil || json.Unmarshal(raw, &output) != nil || output.Text != want {
			t.Fatalf("fixture output was %q, want %q: %v", raw, want, err)
		}
	}
	// An out-of-range prefix, a hole, and a mismatched epoch must all be ignored.
	write(`{"type":"playback.ack","attachment_epoch":1,"chunk_start_seq":1,"chunk_end_seq":3}`)
	write(`{"type":"playback.ack","attachment_epoch":1,"chunk_start_seq":2,"chunk_end_seq":2}`)
	write(`{"type":"playback.ack","attachment_epoch":2,"chunk_start_seq":1,"chunk_end_seq":2}`)
	write(`{"type":"playback.ack","attachment_epoch":1,"chunk_start_seq":1,"chunk_end_seq":1}`)
	// A round trip on the same socket ensures the preceding ACKs were processed.
	write("barrier")
	if _, raw, err := conn.Read(ctx); err != nil || string(raw) != "value:" {
		t.Fatalf("playback barrier: %q %v", raw, err)
	}
}

package appapi

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/appsecret"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/gateway"
	"github.com/semaphoreinf/platform/pkg/ingress"
)

type apiRequest func(method, path, token string, body, result any, want int)

// The fixture organization secret key, distinct from the operator key, and the pinned secret.
var orgSecretKey = bytes.Repeat([]byte{31}, 32)

const (
	preparedSecretName  = "api-token"
	preparedSecretValue = "prepared-secret-0123456789"
)

// preparedReadinessCheck drives one prepared allocation's trusted agent through the plain-HTTP
// control-plane API, as the guest would, and inspects the durable rows it leaves.
type preparedReadinessCheck struct {
	t          *testing.T
	authority  *ingress.Authority
	caPEM      []byte
	ctx        context.Context
	store      *appdir.Store
	allocation string
	worker     string
	request    apiRequest
	api        *httptest.Server
	client     *PreparedWorkerClient
	member     appdir.Member
	// credentialReplaced is set once the relay enrollment replaced the test credential.
	credentialReplaced bool
	// secretVersion is the revision's pinned runtime secret version.
	secretVersion string
}

func newPreparedReadinessCheck(t *testing.T, ctx context.Context, s *Server, store *appdir.Store, authority *ingress.Authority, caPEM []byte,
	allocation, worker string, request apiRequest,
) *preparedReadinessCheck {
	t.Helper()
	return &preparedReadinessCheck{
		t: t, ctx: ctx, store: store, authority: authority, caPEM: caPEM, allocation: allocation, worker: worker, request: request,
		api: httptest.NewServer(s.Handler()),
	}
}

func (c *preparedReadinessCheck) close() { c.api.Close() }

// newClient joins with a real ingress key and certificate; this check never dials it.
func (c *preparedReadinessCheck) newClient() (*PreparedWorkerClient, error) {
	front, err := ingress.NewWorker(1, func(context.Context, string, int64) error { return errors.New("unused") })
	if err != nil {
		return nil, err
	}
	return NewPreparedWorkerClientWith(c.api.URL, c.allocation, c.worker, PreparedWorkerOptions{Ingress: front})
}

const preparedLease = 30 * time.Second

func (c *preparedReadinessCheck) join() (*PreparedWorkerClient, appdir.Member) {
	c.t.Helper()
	client, err := c.newClient()
	if err != nil {
		c.t.Fatal(err)
	}
	m, err := client.Join(c.ctx, appdir.KindAgent, c.allocation, "127.0.0.1", preparedLease)
	if err != nil {
		c.t.Fatalf("prepared worker join: %v", err)
	}
	if m.ID != c.allocation || m.Kind != appdir.KindAgent || m.Epoch < 1 {
		c.t.Fatal("join did not return the allocation's agent incarnation")
	}
	return client, m
}

func (c *preparedReadinessCheck) claim(client *PreparedWorkerClient, m appdir.Member, id string) (appdir.AppRecord, appdir.Replica, bool, error) {
	return client.ClaimSlot(c.ctx, m, appdir.SlotClaim{ReplicaID: id, Host: "127.0.0.1", Port: 18080})
}

func (c *preparedReadinessCheck) epochToken(client *PreparedWorkerClient) string {
	c.t.Helper()
	a, err := client.current()
	if err != nil {
		c.t.Fatal(err)
	}
	return a.token
}

// joinBeforeVerification checks the enrollment-credential join and the enrolling state.
func (c *preparedReadinessCheck) joinBeforeVerification(foreignToken string) {
	t := c.t
	t.Helper()
	root := "/v1/worker-enrollment/" + c.allocation + "/join"
	body := map[string]any{"address": "127.0.0.1", "ttl_ms": preparedLease.Milliseconds(), "ingress_csr": c.csr()}
	c.request(http.MethodPost, root, foreignToken, body, nil, 401)
	c.request(http.MethodPost, root, c.worker, map[string]any{"address": "127.0.0.1", "ttl_ms": 10}, nil, 400)
	// A join without a valid ingress key request never starts an epoch.
	c.request(http.MethodPost, root, c.worker, map[string]any{"address": "127.0.0.1", "ttl_ms": preparedLease.Milliseconds()}, nil, 400)
	c.request(http.MethodPost, root, c.worker, map[string]any{"address": "127.0.0.1", "ttl_ms": preparedLease.Milliseconds(), "ingress_csr": []byte("forged")}, nil, 400)
	c.request(http.MethodPost, "/v1/worker-enrollment/foreign/join", c.worker, body, nil, 404)
	c.requirePhase("waiting_for_agent")
	c.client, c.member = c.join()
	c.requirePhase("verifying_artifacts")
	c.request(http.MethodPost, "/v1/agent/join", c.epochToken(c.client), agentRequest{ID: c.allocation}, nil, 403)
	if _, _, ok, err := c.claim(c.client, c.member, "unverified"); ok || err != nil {
		t.Fatalf("an unverified epoch claimed a replica: claimed=%v err=%v", ok, err)
	}
}

// requireExactEpochReadiness runs after the joined epoch recorded artifact verification.
func (c *preparedReadinessCheck) requireExactEpochReadiness(db *pgx.Conn, revision, specSHA256 string, result appdir.ArtifactPreparationResult) {
	t := c.t
	t.Helper()
	ctx := c.ctx
	first := c.member
	rec, replica, ok, err := c.claim(c.client, first, c.allocation+"-e1")
	if err != nil || !ok {
		t.Fatalf("verified epoch could not claim: %v", err)
	}
	if replica.SpecSHA256 != specSHA256 || rec.SpecSHA256 != specSHA256 || rec.ResolvedImage == nil || !strings.Contains(replica.Endpoint, "127.0.0.1:18080") {
		t.Fatal("claim did not bind the exact prepared release")
	}
	var boundRevision string
	if err := db.QueryRow(ctx, `SELECT org_revision_id FROM app_replicas WHERE replica_id=$1`, replica.ID).Scan(&boundRevision); err != nil || boundRevision != revision {
		t.Fatalf("replica row is not bound to the prepared revision: %v", err)
	}
	c.requireEpochSecretDelivery(rec, first, replica.ID)
	if _, _, ok, err := c.claim(c.client, first, c.allocation+"-e1-second"); ok || err != nil {
		t.Fatalf("one dedicated worker claimed a second replica: claimed=%v err=%v", ok, err)
	}
	// Forged rows: a replica of another spec or revision under this epoch never becomes ready.
	forge := func(set, restore string) {
		t.Helper()
		if _, err := db.Exec(ctx, `UPDATE app_replicas SET `+set+` WHERE replica_id=$1`, replica.ID); err != nil {
			t.Fatal(err)
		}
		if err := c.client.Transition(ctx, first, replica.ID, appdir.StateStarting, appdir.StateReady); !errors.Is(err, appdir.ErrStateConflict) {
			t.Fatalf("forged replica (%s) became ready: %v", set, err)
		}
		if _, err := db.Exec(ctx, `UPDATE app_replicas SET `+restore+` WHERE replica_id=$1`, replica.ID); err != nil {
			t.Fatal(err)
		}
	}
	forge(`spec_sha256=repeat('0',64)`, `spec_sha256='`+specSHA256+`'`)
	forge(`org_revision_id=NULL`, `org_revision_id='`+revision+`'`)
	identity := ingress.WorkerIdentity(c.allocation, first.Epoch)
	if !strings.HasPrefix(replica.Endpoint, "https://") {
		t.Fatalf("prepared replica endpoint is not https: %s", replica.Endpoint)
	}
	forge(`ingress_identity='`+ingress.WorkerIdentity(c.allocation, first.Epoch+1)+`'`, `ingress_identity='`+identity+`'`)
	forge(`ingress_identity=NULL`, `ingress_identity='`+identity+`'`)
	forge(`endpoint=replace(endpoint,'https://','http://')`, `endpoint=replace(endpoint,'http://','https://')`)
	// Clearing the epoch on the verification record also blocks readiness.
	if _, err := db.Exec(ctx, `UPDATE app_worker_enrollment SET artifact_verified_epoch=NULL WHERE allocation_id=$1`, c.allocation); err != nil {
		t.Fatal(err)
	}
	if err := c.client.Transition(ctx, first, replica.ID, appdir.StateStarting, appdir.StateReady); !errors.Is(err, appdir.ErrStateConflict) {
		t.Fatalf("readiness ignored the verification epoch: %v", err)
	}
	if _, err := db.Exec(ctx, `UPDATE app_worker_enrollment SET artifact_verified_epoch=agent_epoch WHERE allocation_id=$1`, c.allocation); err != nil {
		t.Fatal(err)
	}

	// A new incarnation rotates the epoch credential, loses the old replica and must reverify.
	oldToken := c.epochToken(c.client)
	second, member := c.join()
	if member.Epoch <= first.Epoch {
		t.Fatal("rejoin did not advance the epoch")
	}
	if err := c.client.Transition(ctx, first, replica.ID, appdir.StateStarting, appdir.StateReady); err == nil {
		t.Fatal("the previous epoch reported readiness after rejoin")
	}
	c.request(http.MethodPost, "/v1/agent/renew", oldToken, agentRequest{Member: member}, nil, 401)
	stale := first
	stale.TTL = preparedLease
	c.request(http.MethodPost, "/v1/agent/renew", c.epochToken(second), agentRequest{Member: stale}, nil, 403)
	var state string
	if err := db.QueryRow(ctx, `SELECT state FROM app_replicas WHERE replica_id=$1`, replica.ID).Scan(&state); err != nil || state != appdir.StateLost {
		t.Fatalf("rejoin did not settle the previous epoch's replica: %q %v", state, err)
	}
	if _, _, ok, err := c.claim(second, member, c.allocation+"-e2-unverified"); ok || err != nil {
		t.Fatalf("rejoined epoch claimed before reverification: claimed=%v err=%v", ok, err)
	}
	c.request(http.MethodPost, "/v1/worker-enrollment/"+c.allocation+"/artifacts/verified", c.worker, result, nil, 200)
	var verifiedEpoch int64
	if err := db.QueryRow(ctx, `SELECT artifact_verified_epoch FROM app_worker_enrollment WHERE allocation_id=$1`, c.allocation).Scan(&verifiedEpoch); err != nil || verifiedEpoch != member.Epoch {
		t.Fatalf("verification was not recorded for the joined epoch: %v", err)
	}
	c.requirePhase("waiting_for_claim")
	c.requireStartupReports(second, c.client, member, first)
	_, current, ok, err := c.claim(second, member, c.allocation+"-e2")
	if err != nil || !ok {
		t.Fatalf("reverified epoch could not claim: %v", err)
	}
	c.requirePhase("starting")
	if err := second.BeginRetirement(ctx, member, current.ID); !errors.Is(err, appdir.ErrStateConflict) {
		t.Fatalf("a current replica was retired: %v", err)
	}
	if err := second.Transition(ctx, member, current.ID, appdir.StateStarting, appdir.StateReady); err != nil {
		t.Fatalf("exact current epoch could not report readiness: %v", err)
	}
	c.requirePhase("gateway_path_pending")
	if values, err := second.RuntimeSecrets(ctx, member, current.ID); err == nil || len(values) != 0 {
		t.Fatal("secrets were delivered for a replica that is already ready")
	}
	if _, err := c.client.RuntimeSecrets(ctx, first, replica.ID); err == nil {
		t.Fatal("secrets were delivered to a superseded epoch")
	}
	rows, err := second.Replicas(ctx, member)
	var live []appdir.Replica
	for _, row := range rows {
		if row.State != appdir.StateRemoved {
			live = append(live, row)
		}
	}
	if err != nil || len(live) != 1 || live[0].ID != current.ID || live[0].State != appdir.StateReady || !live[0].Current {
		t.Fatalf("ready prepared replica was not current: %+v %v", rows, err)
	}

	// A lapsed lease is fenced, not unauthorized, and a late Leave is a no-op.
	if _, err := db.Exec(ctx, `UPDATE app_members SET expires_at=now()-interval '1 second' WHERE member_id=$1`, c.allocation); err != nil {
		t.Fatal(err)
	}
	if err := second.Renew(ctx, member); !errors.Is(err, appdir.ErrFenced) {
		t.Fatalf("lapsed prepared lease was not fenced: %v", err)
	}
	if err := second.Transition(ctx, member, current.ID, appdir.StateReady, appdir.StateDraining); !errors.Is(err, appdir.ErrFenced) {
		t.Fatalf("lapsed prepared lease changed a replica: %v", err)
	}
	if err := second.Leave(ctx, member); err != nil {
		t.Fatalf("late leave of a lapsed lease failed: %v", err)
	}

	// A generic incarnation of the same member cannot bypass the prepared readiness check.
	generic, err := c.store.Join(ctx, appdir.KindAgent, c.allocation, "127.0.0.1", preparedLease)
	if err != nil {
		t.Fatal(err)
	}
	bypass := appdir.Replica{ID: c.allocation + "-generic", App: rec.App, SpecSHA256: specSHA256, Endpoint: "http://127.0.0.1:18080/", Capacity: 1}
	if err := c.store.AddReplica(ctx, generic, bypass, true); err != nil {
		t.Fatal(err)
	}
	if err := c.store.Transition(ctx, generic, bypass.ID, appdir.StateStarting, appdir.StateReady); !errors.Is(err, appdir.ErrStateConflict) {
		t.Fatalf("generic agent epoch readied a prepared allocation: %v", err)
	}
	if _, err := db.Exec(ctx, `UPDATE app_replicas SET org_revision_id=$2 WHERE replica_id=$1`, bypass.ID, revision); err != nil {
		t.Fatal(err)
	}
	if err := c.store.Transition(ctx, generic, bypass.ID, appdir.StateStarting, appdir.StateReady); !errors.Is(err, appdir.ErrStateConflict) {
		t.Fatalf("an epoch without verification readied the exact revision: %v", err)
	}
	if err := second.Renew(ctx, member); err == nil {
		t.Fatal("the superseded epoch credential still renewed")
	}
	c.client, c.member = second, member
}

func (c *preparedReadinessCheck) fence(db *pgx.Conn) {
	c.t.Helper()
	if _, err := db.Exec(c.ctx, `UPDATE app_members SET expires_at=now()-interval '1 second' WHERE member_id=$1`, c.allocation); err != nil {
		c.t.Fatal(err)
	}
}

func bundleWeights(t *testing.T, dir string) string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*", "*", "*", "files", "weights"))
	if err != nil || len(files) != 1 {
		t.Fatalf("worker bundle not found: %v %v", files, err)
	}
	return files[0]
}

// corruptThenRepair alters one verified file in the worker's store and fences the epoch.
// Every later join refuses the bundle, so nothing claims or starts. Restoring the exact bytes
// lets the next join verify the bundle again and serve at a newer epoch.
func (c *preparedReadinessCheck) corruptThenRepair(db *pgx.Conn, dir string, epoch int64, containers func() []string,
	waitReady func(int64) (string, int64), stderr *lockedBuffer,
) (string, int64) {
	t := c.t
	t.Helper()
	ctx := c.ctx
	weights := bundleWeights(t, dir)
	original, err := os.ReadFile(weights)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(weights, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(weights, bytes.Repeat([]byte{'x'}, len(original)), 0o644); err != nil {
		t.Fatal(err)
	}
	c.fence(db)
	// Hold until a rejoin has refused the bundle (at least 8 s), asserting nothing starts.
	minimum, deadline := time.Now().Add(8*time.Second), time.Now().Add(45*time.Second)
	for time.Now().Before(minimum) || !strings.Contains(stderr.String(), "differs from the manifest") {
		if time.Now().After(deadline) {
			break
		}
		var running int
		if err := db.QueryRow(ctx, `SELECT count(*) FROM app_replicas WHERE agent_id=$1 AND agent_epoch>$2 AND state IN ('starting','ready')`,
			c.allocation, epoch).Scan(&running); err != nil {
			t.Fatal(err)
		}
		if running != 0 {
			t.Fatal("a replica started from a corrupt bundle")
		}
		time.Sleep(250 * time.Millisecond)
	}
	if st := c.status(); st.Phase != "verifying_artifacts" && st.Phase != "waiting_for_agent" {
		t.Fatalf("corrupt bundle phase %q", st.Phase)
	}
	if n := len(containers()); n != 0 {
		t.Fatalf("%d containers ran with a corrupt bundle", n)
	}
	if !strings.Contains(stderr.String(), "differs from the manifest") {
		t.Fatalf("worker did not report the refused bundle:\n%s", stderr.String())
	}
	if err := os.WriteFile(weights, original, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(weights, 0o444); err != nil {
		t.Fatal(err)
	}
	replica, recovered := waitReady(epoch)
	c.requirePhase("gateway_path_pending")
	return replica, recovered
}

// wipeAndRedownload removes the worker's bundle and fences the epoch. The next join downloads
// the pinned object versions again and records verification for its own epoch. On a Linux
// host the exact replica then starts. Docker Desktop for macOS keeps a stale view of a
// republished bind-mount directory, so there the remote agent must instead record the
// container creation failure; both outcomes are checked explicitly.
func (c *preparedReadinessCheck) wipeAndRedownload(db *pgx.Conn, dir string, epoch int64) int64 {
	t := c.t
	t.Helper()
	weights := bundleWeights(t, dir)
	if err := os.RemoveAll(filepath.Dir(filepath.Dir(weights))); err != nil {
		t.Fatal(err)
	}
	c.fence(db)
	deadline := time.Now().Add(time.Minute)
	for {
		st := c.status()
		if st.AgentEpoch != nil && *st.AgentEpoch > epoch && st.VerifiedEpoch != nil && *st.VerifiedEpoch == *st.AgentEpoch {
			if _, err := os.Stat(bundleWeights(t, dir)); err != nil {
				t.Fatal("verification was recorded without a downloaded bundle")
			}
			for _, r := range st.Replicas {
				if r.Epoch != *st.AgentEpoch {
					continue
				}
				if r.State == appdir.StateReady {
					t.Logf("redownloaded bundle verified at epoch %d; the exact replica is ready", *st.AgentEpoch)
					return *st.AgentEpoch
				}
				if r.FailureReason == "phase_failed" && r.StartupPhase == string(appcontrol.StartupCreate) && r.FailedAt != nil {
					t.Logf("redownloaded bundle verified at epoch %d; this Docker host refused the republished bind mount", *st.AgentEpoch)
					return *st.AgentEpoch
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("wiped bundle was not redownloaded and acted on: %+v", st)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// suspendWithConfirmedStop suspends the app. The worker retires its replica, stops the
// container and confirms the stop; only then can suspension finish and admission resume.
func (c *preparedReadinessCheck) suspendWithConfirmedStop(db *pgx.Conn, owner, org, app, replica string, containers func() []string,
	waitReady func(int64) (string, int64), epoch int64,
) string {
	t := c.t
	t.Helper()
	ctx := c.ctx
	if _, err := c.store.SetOrgAppTraffic(ctx, owner, org, app, "suspend"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Minute)
	for {
		var state string
		if err := db.QueryRow(ctx, `SELECT state FROM app_replicas WHERE replica_id=$1`, replica).Scan(&state); err != nil {
			t.Fatal(err)
		}
		if state == appdir.StateRemoved {
			break
		}
		if state != appdir.StateReady && state != appdir.StateRetiring {
			t.Fatalf("suspended replica moved to %q instead of a confirmed stop", state)
		}
		if time.Now().After(deadline) {
			t.Fatalf("suspended replica was not retired: %s", state)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if n := len(containers()); n != 0 {
		t.Fatalf("%d app containers remained after the confirmed stop", n)
	}
	for {
		_, err := c.store.SetOrgAppTraffic(ctx, owner, org, app, "resume")
		if err == nil {
			break
		}
		if !errors.Is(err, appdir.ErrSuspensionPending) || time.Now().After(deadline) {
			t.Fatalf("resume after confirmed stop: %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	var current int64
	if err := db.QueryRow(ctx, `SELECT epoch FROM app_members WHERE member_id=$1`, c.allocation).Scan(&current); err != nil || current != epoch {
		t.Fatalf("suspension changed the worker epoch: %d %v", current, err)
	}
	next, _ := waitReady(epoch - 1)
	if next == replica {
		t.Fatal("resume reused the retired replica")
	}
	c.requirePhase("gateway_path_pending")
	return next
}

// deniedEgressProbe runs inside the app container and reports every path it could reach.
const deniedEgressProbe = `import json, socket, sys
reached = []
for host, port in json.loads(sys.argv[1]):
    try:
        socket.create_connection((host, port), timeout=3).close()
        reached.append("%s:%d" % (host, port))
    except OSError:
        pass
for name in ("example.com", "host.docker.internal"):
    try:
        socket.gethostbyname(name)
        reached.append("dns:" + name)
    except OSError:
        pass
print(json.dumps(reached))
`

// requireDeniedEgress checks the app is confined to one internal network and cannot reach
// instance metadata, the internet, the host's databases and stores, the bridge gateway, or DNS.
func (c *preparedReadinessCheck) requireDeniedEgress(container string) {
	t := c.t
	t.Helper()
	ctx := c.ctx
	raw, err := exec.CommandContext(ctx, "docker", "inspect", "--format", "{{json .NetworkSettings.Networks}}", container).Output()
	var networks map[string]json.RawMessage
	if err != nil || json.Unmarshal(raw, &networks) != nil || len(networks) != 1 {
		t.Fatalf("app container networks: %s %v", raw, err)
	}
	for name := range networks {
		internal, err := exec.CommandContext(ctx, "docker", "network", "inspect", "--format", "{{.Internal}}", name).Output()
		if err != nil || strings.TrimSpace(string(internal)) != "true" {
			t.Fatalf("app network %s is not internal", name)
		}
	}
	port := func(raw string) int {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		p, err := strconv.Atoi(u.Port())
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	pg, minio := port(os.Getenv("SEMA_TEST_PG")), port(os.Getenv("SEMA_TEST_MINIO"))
	targets, err := json.Marshal([][2]any{
		{"169.254.169.254", 80},
		{"1.1.1.1", 443},
		{"8.8.8.8", 53},
		{"host.docker.internal", pg},
		{"host.docker.internal", minio},
		{"172.17.0.1", pg},
		{"172.17.0.1", minio},
		{"192.168.65.254", pg},
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.CommandContext(ctx, "docker", "exec", container, "python", "-I", "-c", deniedEgressProbe, string(targets)).Output()
	var reached []string
	if err != nil || json.Unmarshal(out, &reached) != nil {
		t.Fatalf("egress probe did not run: %q %v", out, err)
	}
	if len(reached) != 0 {
		t.Fatalf("the app reached denied network paths: %v", reached)
	}
}

// requireMountedSecret checks the pinned value reached the app only as a read-only tmpfs file.
func (c *preparedReadinessCheck) requireMountedSecret(container string, mounts []struct {
	Destination string
	RW          bool
},
) {
	t := c.t
	t.Helper()
	ctx := c.ctx
	readOnly := false
	for _, m := range mounts {
		readOnly = readOnly || (m.Destination == "/run/semaphore/secrets" && !m.RW)
	}
	if !readOnly {
		t.Fatal("runtime secrets were not mounted read-only")
	}
	out, err := exec.CommandContext(ctx, "docker", "exec", container, "cat", "/run/semaphore/secrets/"+preparedSecretName).Output()
	if err != nil || string(out) != preparedSecretValue {
		t.Fatalf("app did not receive the pinned secret file: %v", err)
	}
	env, err := exec.CommandContext(ctx, "docker", "inspect", "--format", "{{json .Config.Env}} {{.HostConfig.LogConfig.Type}}", container).Output()
	if err != nil || strings.Contains(string(env), preparedSecretValue) || !strings.HasSuffix(strings.TrimSpace(string(env)), " none") {
		t.Fatalf("secret reached the container environment or persistent logs: %v", err)
	}
}

// requireEpochSecretDelivery checks hosted delivery for this epoch's starting replica only.
func (c *preparedReadinessCheck) requireEpochSecretDelivery(rec appdir.AppRecord, m appdir.Member, replica string) {
	t := c.t
	t.Helper()
	ctx := c.ctx
	if !rec.RuntimeSecrets {
		t.Fatal("claim did not require the revision's runtime secrets")
	}
	values, err := c.client.RuntimeSecrets(ctx, m, replica)
	if err != nil || len(values) != 1 || values[0].Name != preparedSecretName || string(values[0].Value) != preparedSecretValue {
		t.Fatalf("pinned secret was not delivered to the starting replica: %v", err)
	}
	appsecret.ClearRuntimeSecrets(values)
	if _, err := c.client.RuntimeSecrets(ctx, m, replica+"-other"); err == nil {
		t.Fatal("secrets were delivered for another replica")
	}
	// A generic agent credential never receives hosted runtime secrets.
	generic, err := c.store.CreateAgentToken(ctx, "generic-secret-probe")
	if err != nil {
		t.Fatal(err)
	}
	probe := appdir.Member{ID: "generic-secret-probe", Kind: appdir.KindAgent, Epoch: 1, TTL: preparedLease}
	c.request(http.MethodPost, "/v1/agent/secrets", generic, agentRequest{Member: probe, ReplicaID: replica}, nil, 409)
	stale := m
	stale.Epoch++
	c.request(http.MethodPost, "/v1/agent/secrets", c.epochToken(c.client), agentRequest{Member: stale, ReplicaID: replica}, nil, 403)
}

// status reads the operator lifecycle view of the allocation.
func (c *preparedReadinessCheck) status() appdir.PreparedWorkerStatus {
	c.t.Helper()
	var st appdir.PreparedWorkerStatus
	root := "/v1/worker-enrollment/" + c.allocation + "/status"
	c.request(http.MethodGet, root, c.worker, nil, nil, 401)
	c.request(http.MethodGet, root, admin, nil, &st, 200)
	return st
}

func (c *preparedReadinessCheck) requirePhase(want string) appdir.PreparedWorkerStatus {
	c.t.Helper()
	st := c.status()
	if st.Phase != want {
		c.t.Fatalf("allocation phase %q, want %q", st.Phase, want)
	}
	return st
}

// requireStartupReports records phases and a safe failure on a starting replica of the current
// epoch, refuses free text and superseded epochs, then clears the failed slot.
func (c *preparedReadinessCheck) requireStartupReports(current, stale *PreparedWorkerClient, m, old appdir.Member) {
	t := c.t
	t.Helper()
	ctx := c.ctx
	_, row, ok, err := c.claim(current, m, c.allocation+"-e2-report")
	if err != nil || !ok {
		t.Fatalf("claim for startup report: %v", err)
	}
	if err := current.RecordStartupPhase(ctx, m, row.ID, appcontrol.StartupMount); err != nil {
		t.Fatal(err)
	}
	if err := current.RecordStartupPhase(ctx, m, row.ID, "free text"); !errors.Is(err, appdir.ErrStateConflict) {
		t.Fatalf("an unknown startup phase was stored: %v", err)
	}
	if err := current.RecordStartupFailure(ctx, m, row.ID, appdir.StartupFailureWrite{Reason: "anything the app printed"}); !errors.Is(err, appdir.ErrStateConflict) {
		t.Fatalf("a free-text failure reason was stored: %v", err)
	}
	if err := stale.RecordStartupPhase(ctx, old, row.ID, appcontrol.StartupApplication); err == nil {
		t.Fatal("a superseded epoch wrote a startup phase")
	}
	if err := current.RecordStartupFailure(ctx, m, row.ID, appdir.StartupFailureWrite{Phase: appcontrol.StartupApplication, Reason: "startup_timeout"}); err != nil {
		t.Fatal(err)
	}
	st := c.requirePhase(appdir.StateFailed)
	if len(st.Replicas) == 0 || st.Replicas[0].ID != row.ID || st.Replicas[0].StartupPhase != string(appcontrol.StartupApplication) ||
		st.Replicas[0].FailureReason != "startup_timeout" || st.Replicas[0].FailedAt == nil {
		t.Fatalf("status did not report the safe startup failure: %+v", st.Replicas)
	}
	if err := current.Transition(ctx, m, row.ID, appdir.StateFailed, appdir.StateRemoved); err != nil {
		t.Fatal(err)
	}
	c.requirePhase("waiting_for_claim")
}

func (c *preparedReadinessCheck) refusedAfterRelease() {
	c.t.Helper()
	if st := c.status(); st.Phase != "stopped" && st.Phase != "cleanup_pending" {
		c.t.Fatalf("released allocation phase %q", st.Phase)
	}
	client, err := c.newClient()
	if err != nil {
		c.t.Fatal(err)
	}
	if _, err := client.Join(c.ctx, appdir.KindAgent, c.allocation, "127.0.0.1", preparedLease); err == nil {
		c.t.Fatal("released allocation accepted a worker join")
	}
}

// runCompiledBootstrap runs the trusted guest bootstrap binary against the loopback API with a
// fresh artifact store and real Docker. It must download and verify the bundle for its own
// epoch, start the exact replica, report readiness, and remove the container on stop.
func (c *preparedReadinessCheck) runCompiledBootstrap(binary string, db *pgx.Conn, owner, org, app, revision, specSHA256 string) {
	t := c.t
	t.Helper()
	ctx := c.ctx
	dir := filepath.Join(t.TempDir(), "bootstrap-store")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := probe.Addr().(*net.TCPAddr).Port
	_ = probe.Close()
	ingressProbe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ingressPort := ingressProbe.Addr().(*net.TCPAddr).Port
	_ = ingressProbe.Close()
	label := "label=semaphore.agent=" + c.allocation
	// listed returns this allocation's containers; extra filters narrow it to app containers.
	listed := func(filters ...string) []string {
		t.Helper()
		args := []string{"ps", "-aq", "--filter", label}
		for _, f := range filters {
			args = append(args, "--filter", f)
		}
		out, err := exec.CommandContext(context.WithoutCancel(ctx), "docker", args...).Output()
		if err != nil {
			t.Fatalf("docker ps: %v", err)
		}
		return strings.Fields(string(out))
	}
	// containers counts app containers; each also has a runtime secret helper.
	containers := func() []string { return listed("label=semaphore.replica") }
	// The earlier test credential expires, so the worker must enroll itself through the relay.
	if _, err := db.Exec(ctx, `UPDATE app_worker_enrollment SET credential_expires_at=clock_timestamp()-interval '1 second'
WHERE allocation_id=$1`, c.allocation); err != nil {
		t.Fatal(err)
	}
	var stderr lockedBuffer
	cmd := exec.CommandContext(ctx, binary, "prepared-worker", "--allocation", c.allocation, "--artifact-root", dir,
		"--base-port", strconv.Itoa(port), "--ingress-port", strconv.Itoa(ingressPort), "--ttl", "5s",
		"--enroll-stdio", "--identity", "local-test", "--provider-ref", "local-fake")
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "SEMA_WORKER_ARTIFACT_TOKEN=") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, "SEMA_API_URL="+c.api.URL)
	cmd.Stderr = &stderr
	relayIn, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	relayOut, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// The compiled operator relay carries the worker's one key line to the control plane and
	// the challenge back. Nothing else may appear on the worker's stdout.
	stdout := bufio.NewReader(relayOut)
	line, err := stdout.ReadBytes('\n')
	var relay struct {
		Allocation string `json:"allocation_id"`
		PublicKey  string `json:"public_key"`
	}
	if err != nil || json.Unmarshal(line, &relay) != nil || relay.Allocation != c.allocation {
		t.Fatalf("worker relay request: %q %v\n%s", line, err, stderr.String())
	}
	root := "/v1/worker-enrollment/" + c.allocation
	operator := exec.CommandContext(ctx, binary, "worker-relay", "--allocation", c.allocation)
	operator.Env = append(os.Environ(), "SEMA_API_URL="+c.api.URL, "SEMA_APP_ADMIN_TOKEN="+admin)
	operator.Stdin = bytes.NewReader(line)
	var operatorErr bytes.Buffer
	operator.Stderr = &operatorErr
	relayed, err := operator.Output()
	if err != nil || strings.Count(string(relayed), "\n") != 1 {
		t.Fatalf("compiled worker relay: %v %s", err, operatorErr.String())
	}
	c.credentialReplaced = true
	// A relay for another allocation is refused before it reaches the control plane.
	foreignRelay := exec.CommandContext(ctx, binary, "worker-relay", "--allocation", "another-allocation")
	foreignRelay.Env = operator.Env
	foreignRelay.Stdin = bytes.NewReader(line)
	if out, err := foreignRelay.Output(); err == nil || len(out) != 0 {
		t.Fatal("worker relay accepted a key line for another allocation")
	}
	if _, err := relayIn.Write(relayed); err != nil {
		t.Fatal(err)
	}
	_ = relayIn.Close()
	rest := make(chan []byte, 1)
	go func() {
		extra, _ := io.ReadAll(stdout)
		rest <- extra
	}()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	stopped := false
	t.Cleanup(func() {
		if !stopped {
			_ = cmd.Process.Kill()
			if err := <-done; err != nil {
				t.Logf("bootstrap killed during cleanup: %v", err)
			}
		}
		for _, id := range listed() {
			_ = exec.Command("docker", "rm", "-f", id).Run()
		}
	})
	waitReady := func(after int64) (string, int64) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Minute)
		for {
			select {
			case err := <-done:
				stopped = true
				t.Fatalf("bootstrap exited before readiness: %v\n%s", err, stderr.String())
			default:
			}
			if time.Now().After(deadline) {
				t.Fatalf("bootstrap replica did not become ready:\n%s", stderr.String())
			}
			var id string
			var epoch int64
			err := db.QueryRow(ctx, `
SELECT r.replica_id,r.agent_epoch FROM app_replicas r JOIN app_worker_enrollment e ON e.allocation_id=r.agent_id
WHERE r.agent_id=$1 AND r.state='ready' AND r.agent_epoch=e.agent_epoch AND e.artifact_verified_epoch=e.agent_epoch
  AND r.org_revision_id=$2 AND r.spec_sha256=$3 AND r.agent_epoch>$4`, c.allocation, revision, specSHA256, after).Scan(&id, &epoch)
			if err == nil {
				return id, epoch
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				t.Fatal(err)
			}
			time.Sleep(250 * time.Millisecond)
		}
	}
	replicaID, epoch := waitReady(c.member.Epoch)
	// No gateway has probed the mutual TLS route yet, so the ready replica is not admittable.
	if st := c.requirePhase("gateway_path_pending"); st.Replicas[0].StartupPhase != string(appcontrol.StartupApplication) || st.Replicas[0].GatewayPathHealthy {
		t.Fatalf("the remote agent did not record its startup phases: %+v", st.Replicas[0])
	}
	if epoch <= c.member.Epoch {
		t.Fatal("bootstrap did not start a new epoch")
	}
	// The expired test credential and the redeemed challenge are both spent.
	c.request(http.MethodPost, root+"/join", c.worker, map[string]any{"address": "127.0.0.1", "ttl_ms": 5000, "ingress_csr": c.csr()}, nil, 401)
	c.request(http.MethodPost, root+"/challenge", admin, map[string]string{"public_key": relay.PublicKey}, nil, 409)
	ids := containers()
	if len(ids) != 1 {
		t.Fatalf("expected one exact container, found %d", len(ids))
	}
	var mounts []struct {
		Destination string
		RW          bool
	}
	raw, err := exec.CommandContext(ctx, "docker", "inspect", "--format", "{{json .Mounts}}", ids[0]).Output()
	if err != nil || json.Unmarshal(raw, &mounts) != nil {
		t.Fatalf("docker inspect: %v", err)
	}
	readOnly := false
	for _, m := range mounts {
		readOnly = readOnly || (m.Destination == appspec.ArtifactMountRoot && !m.RW)
	}
	if !readOnly {
		t.Fatal("verified bundle was not mounted read-only at the artifact root")
	}
	c.requireMountedSecret(ids[0], mounts)
	c.requireDeniedEgress(ids[0])
	endpoint := "http://127.0.0.1:" + strconv.Itoa(port)
	resp, err := http.Post(endpoint+"/echo", "application/octet-stream", strings.NewReader("prepared"))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "prepared" {
		t.Fatalf("exact replica did not serve: %d", resp.StatusCode)
	}
	var advertised string
	if err := db.QueryRow(ctx, `SELECT endpoint FROM app_replicas WHERE replica_id=$1`, replicaID).Scan(&advertised); err != nil ||
		advertised != "https://127.0.0.1:"+strconv.Itoa(ingressPort)+"/echo" {
		t.Fatalf("replica did not advertise its mutual TLS ingress: %q %v", advertised, err)
	}
	ingressURL := "https://127.0.0.1:" + strconv.Itoa(ingressPort)
	if resp, err := http.Get("http://127.0.0.1:" + strconv.Itoa(ingressPort) + "/health"); err == nil {
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusOK || len(raw) == 32 {
			t.Fatal("plain HTTP reached the app through the ingress")
		}
	}
	c.gatewaySession(db, owner, org, app, replicaID, endpoint)
	// Fence the running epoch. The bootstrap rejoins, re-verifies its existing bundle for the
	// new epoch inside Join, and readies a fresh exact replica before serving again.
	if _, err := db.Exec(ctx, `UPDATE app_members SET expires_at=now()-interval '1 second' WHERE member_id=$1`, c.allocation); err != nil {
		t.Fatal(err)
	}
	firstReplica := replicaID
	replicaID, rejoined := waitReady(epoch)
	// The rejoined worker reaped its labelled containers, so the earlier epoch is removed.
	var earlier string
	if err := db.QueryRow(ctx, `SELECT state FROM app_replicas WHERE replica_id=$1`, firstReplica).Scan(&earlier); err != nil || earlier != appdir.StateRemoved {
		t.Fatalf("earlier epoch replica after confirmed reap: %q %v", earlier, err)
	}
	if ids := containers(); len(ids) != 1 {
		t.Fatalf("expected one exact container after rejoin, found %d", len(ids))
	}
	// The rejoin rotated the ingress certificate: only the new epoch identity is served.
	gw := c.gatewayCredential()
	var generation int64
	if err := db.QueryRow(ctx, `SELECT generation FROM app_replicas WHERE replica_id=$1`, replicaID).Scan(&generation); err != nil {
		t.Fatal(err)
	}
	bound := http.Header{ingress.ReplicaHeader: {replicaID}, ingress.GenerationHeader: {strconv.FormatInt(generation, 10)}}
	if _, err := ingressGet(ctx, gw.TLSConfig(ingress.WorkerIdentity(c.allocation, epoch)), ingressURL+"/health", bound); err == nil {
		t.Fatal("the previous epoch identity was still served after rejoin")
	}
	if code, err := ingressGet(ctx, gw.TLSConfig(ingress.WorkerIdentity(c.allocation, rejoined)), ingressURL+"/health", bound); err != nil || code != http.StatusOK {
		t.Fatalf("current epoch ingress: %d %v", code, err)
	}
	stale := http.Header{ingress.ReplicaHeader: {replicaID}, ingress.GenerationHeader: {strconv.FormatInt(generation+1, 10)}}
	if code, err := ingressGet(ctx, gw.TLSConfig(ingress.WorkerIdentity(c.allocation, rejoined)), ingressURL+"/health", stale); err != nil || code != http.StatusConflict {
		t.Fatalf("ingress forwarded a generation it does not serve: %d %v", code, err)
	}
	replicaID, rejoined = c.corruptThenRepair(db, dir, rejoined, containers, waitReady, &stderr)
	_ = c.suspendWithConfirmedStop(db, owner, org, app, replicaID, containers, waitReady, rejoined)
	rejoined = c.wipeAndRedownload(db, dir, rejoined)
	// Disabling the pinned version blocks every later start: the fenced worker cannot even
	// start a new epoch, so no replica of this revision runs again.
	if err := c.store.DisableOrgSecretVersion(ctx, owner, org, app, c.secretVersion); err != nil {
		t.Fatalf("disable pinned secret version: %v", err)
	}
	if _, err := db.Exec(ctx, `UPDATE app_members SET expires_at=now()-interval '1 second' WHERE member_id=$1`, c.allocation); err != nil {
		t.Fatal(err)
	}
	blocked := time.Now().Add(10 * time.Second)
	for time.Now().Before(blocked) {
		var running int
		if err := db.QueryRow(ctx, `SELECT count(*) FROM app_replicas WHERE agent_id=$1 AND agent_epoch>$2 AND state IN ('starting','ready')`,
			c.allocation, rejoined).Scan(&running); err != nil {
			t.Fatal(err)
		}
		if running != 0 {
			t.Fatal("a replica started after its pinned secret version was disabled")
		}
		time.Sleep(250 * time.Millisecond)
	}
	if left := containers(); len(left) != 0 {
		t.Fatalf("a container ran after the pinned secret version was disabled: %d", len(left))
	}
	if !strings.Contains(stderr.String(), "prepared worker join: 409") {
		t.Fatalf("worker did not report the refused join:\n%s", stderr.String())
	}
	var joinedAfter int64
	if err := db.QueryRow(ctx, `SELECT epoch FROM app_members WHERE member_id=$1`, c.allocation).Scan(&joinedAfter); err != nil || joinedAfter != rejoined {
		t.Fatalf("a worker epoch started after the pinned secret version was disabled: %d %v", joinedAfter, err)
	}
	if !strings.Contains(stderr.String(), "rejoining with a new epoch") {
		t.Fatalf("epoch %d was not reached through a fenced rejoin:\n%s", rejoined, stderr.String())
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		stopped = true
		if err != nil {
			t.Fatalf("bootstrap stop: %v\n%s", err, stderr.String())
		}
	case <-time.After(time.Minute):
		t.Fatal("bootstrap did not stop")
	}
	if left := listed(); len(left) != 0 {
		t.Fatalf("stop left %d containers, including secret helpers", len(left))
	}
	volumes, err := exec.CommandContext(ctx, "docker", "volume", "ls", "-q", "--filter", label).Output()
	if err != nil || len(strings.Fields(string(volumes))) != 0 {
		t.Fatalf("stop left runtime secret volumes: %q %v", volumes, err)
	}
	networks, err := exec.CommandContext(ctx, "docker", "network", "ls", "-q", "--filter", label).Output()
	if err != nil || len(strings.Fields(string(networks))) != 0 {
		t.Fatalf("stop left internal networks: %q %v", networks, err)
	}
	// A fenced worker does not leave; the control plane's sweeper settles its lapsed epoch.
	if _, err := c.store.Sweep(ctx); err != nil {
		t.Fatalf("control-plane sweep after stop: %v", err)
	}
	var state string
	var leased bool
	if err := db.QueryRow(ctx, `SELECT r.state,m.expires_at>now() FROM app_replicas r JOIN app_members m ON m.member_id=r.agent_id
WHERE r.replica_id=$1`, replicaID).Scan(&state, &leased); err != nil || state == appdir.StateReady || leased {
		t.Fatalf("stop did not settle the replica and lease: %q leased=%v %v", state, leased, err)
	}
	if extra := <-rest; len(bytes.TrimSpace(extra)) != 0 {
		t.Fatalf("worker wrote more than its relay request to stdout: %q", extra)
	}
	if strings.Contains(stderr.String(), "aw_") || strings.Contains(stderr.String(), "ae_") || strings.Contains(stderr.String(), preparedSecretValue) {
		t.Fatal("bootstrap logged a worker credential or runtime secret")
	}
}

// gatewaySession admits one granted WebSocket session through a real durable gateway to the
// prepared replica, echoes through it, and waits for the restart-after-session recycle to pass
// the readiness check again with a new generation under the same epoch.
func (c *preparedReadinessCheck) gatewaySession(db *pgx.Conn, owner, org, app, replicaID, direct string) {
	t := c.t
	t.Helper()
	ctx, cancel := context.WithCancel(c.ctx)
	defer cancel()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	c.foreignProbeRefused(owner, org, app, replicaID)
	credential := c.gatewayCredential()
	authority, err := appdir.NewGateway(ctx, appdir.GatewayConfig{
		Store: c.store, ID: "prepared-gateway", Address: listener.Addr().String(), TTL: 10 * time.Second,
		Tick: 100 * time.Millisecond, QueueTimeout: 2 * time.Second, SessionGrants: true, Ingress: credential,
	})
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := gateway.NewAppProxy(gateway.AppProxyConfig{
		Authority: authority, Authenticator: authority, GrantAuthority: authority,
		Ingress: credential,
	})
	if err != nil {
		t.Fatal(err)
	}
	runDone := make(chan error, 1)
	go func() { runDone <- authority.Run(ctx) }()
	server := &http.Server{Handler: proxy, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = server.Serve(listener) }()
	defer func() {
		cleanup, done := context.WithTimeout(context.WithoutCancel(c.ctx), 30*time.Second)
		defer done()
		_ = server.Shutdown(cleanup)
		if err := proxy.Close(cleanup); err != nil {
			t.Errorf("close gateway proxy: %v", err)
		}
		cancel()
		if err := <-runDone; err != nil {
			t.Logf("gateway run ended: %v", err)
		}
		if err := authority.Leave(cleanup); err != nil {
			t.Errorf("leave gateway: %v", err)
		}
	}()
	var generation int64
	if err := db.QueryRow(ctx, `SELECT generation FROM app_replicas WHERE replica_id=$1`, replicaID).Scan(&generation); err != nil {
		t.Fatal(err)
	}
	instance := func() string {
		t.Helper()
		resp, err := http.Get(direct + "/health")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != http.StatusOK || len(body) == 0 {
			t.Fatalf("replica health: %d %v", resp.StatusCode, err)
		}
		return string(body)
	}
	before := instance()
	c.waitGatewayPath(replicaID, generation)
	issuer, err := c.store.IssueOrgAppSessionKey(ctx, owner, org, app, "prepared session backend", 600)
	if err != nil {
		t.Fatal(err)
	}
	grant, err := c.store.IssueSessionGrant(ctx, issuer.Token, org, app, 30)
	if err != nil {
		t.Fatal(err)
	}
	conn, res, err := websocket.Dial(ctx, "ws://"+listener.Addr().String()+"/v1/apps/"+app+"/sessions",
		&websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + grant.Token}}})
	if err != nil {
		t.Fatalf("granted session through the gateway: %v", err)
	}
	session := res.Header.Get("X-Semaphore-Session-ID")
	if err := conn.Write(ctx, websocket.MessageBinary, []byte("through the gateway")); err != nil {
		t.Fatal(err)
	}
	if kind, data, err := conn.Read(ctx); err != nil || kind != websocket.MessageBinary || string(data) != "through the gateway" {
		t.Fatalf("gateway echo: %v %q %v", kind, data, err)
	}
	var routed string
	var state string
	if err := db.QueryRow(ctx, `SELECT replica_id,state FROM app_sessions WHERE session_id=$1`, session).Scan(&routed, &state); err != nil ||
		routed != replicaID || state != "connected" {
		t.Fatalf("session was not connected to the prepared replica: %q %q %v", routed, state, err)
	}
	c.requirePhase("serving")
	if err := conn.Close(websocket.StatusNormalClosure, ""); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Minute)
	for {
		var ended bool
		var replicaState string
		var current int64
		err := db.QueryRow(ctx, `
SELECT s.state='ended',r.state,r.generation FROM app_sessions s JOIN app_replicas r ON r.replica_id=s.replica_id
WHERE s.session_id=$1`, session).Scan(&ended, &replicaState, &current)
		if err != nil {
			t.Fatal(err)
		}
		if ended && replicaState == appdir.StateReady && current == generation+1 {
			if instance() == before {
				t.Fatal("restart-after-session recycle kept the previous app process")
			}
			// The recycled generation is admittable only after the gateway probes it again.
			c.waitGatewayPath(replicaID, generation+1)
			c.refusedWithoutIngress(ctx, db, authority, owner, org, app, issuer.Token)
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("session end did not recycle the prepared replica: ended=%v state=%s generation=%d", ended, replicaState, current)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// csr is a valid ingress key request, so join refusals test the credential, not the request.
func (c *preparedReadinessCheck) csr() []byte {
	c.t.Helper()
	probe, err := ingress.NewWorker(1, func(context.Context, string, int64) error { return nil })
	if err != nil {
		c.t.Fatal(err)
	}
	csr, err := probe.NewCSR()
	if err != nil {
		c.t.Fatal(err)
	}
	return csr
}

// waitGatewayPath waits for a passing gateway-path probe of this replica generation.
func (c *preparedReadinessCheck) waitGatewayPath(replica string, generation int64) {
	t := c.t
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		for _, r := range c.status().Replicas {
			if r.ID == replica && r.Generation == generation && r.GatewayPathHealthy && r.GatewayPathFailure == "" {
				if r.GatewayPathCheckedAt == nil || !r.NativeProbeVerified {
					t.Fatalf("passing gateway-path probe without timestamp or native exchange: %+v", r)
				}
				if st := c.status(); st.Phase != "ready" && st.Phase != "serving" {
					t.Fatalf("probed replica phase %q", st.Phase)
				}
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("gateway path of %s generation %d was not probed", replica, generation)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// foreignProbeRefused runs a gateway whose ingress credential comes from another CA. Its probe
// must fail with a fixed code, and the replica stays unadmittable through any gateway.
func (c *preparedReadinessCheck) foreignProbeRefused(owner, org, app, replica string) {
	t := c.t
	t.Helper()
	other, otherPEM, _, err := ingress.GenerateAuthority(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	foreign := &preparedReadinessCheck{t: t, authority: other, caPEM: otherPEM}
	ctx, cancel := context.WithCancel(c.ctx)
	authority, err := appdir.NewGateway(ctx, appdir.GatewayConfig{
		Store: c.store, ID: "foreign-ingress-gateway", Address: "127.0.0.1:1", TTL: 10 * time.Second,
		Tick: 100 * time.Millisecond, QueueTimeout: time.Second, SessionGrants: true, Ingress: foreign.gatewayCredential(),
	})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- authority.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Logf("foreign gateway run ended: %v", err)
		}
		if err := authority.Leave(context.WithoutCancel(c.ctx)); err != nil {
			t.Errorf("leave foreign gateway: %v", err)
		}
	}()
	deadline := time.Now().Add(30 * time.Second)
	for {
		for _, r := range c.status().Replicas {
			if r.ID == replica && r.GatewayPathFailure != "" {
				if r.GatewayPathHealthy || r.GatewayPathFailure != "unreachable" || r.GatewayPathCheckedAt == nil {
					t.Fatalf("foreign-CA probe result: %+v", r)
				}
				c.requirePhase("gateway_path_pending")
				// Admission itself refuses the unprobed generation, not just the status view.
				issuer, err := c.store.IssueOrgAppSessionKey(c.ctx, owner, org, app, "unprobed admission", 600)
				if err != nil {
					t.Fatal(err)
				}
				grant, err := c.store.IssueSessionGrant(c.ctx, issuer.Token, org, app, 30)
				if err != nil {
					t.Fatal(err)
				}
				if lease, err := authority.AcquireGrant(c.ctx, grant.Token, app); err == nil {
					_ = authority.Release(context.WithoutCancel(c.ctx), lease, "test_refused", false)
					t.Fatal("a replica without a passing gateway-path probe was admitted")
				}
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("foreign-CA gateway did not record a failed probe")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// gatewayCredential issues a gateway client certificate from the test ingress authority.
func (c *preparedReadinessCheck) gatewayCredential() *ingress.GatewayClient {
	t := c.t
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := c.authority.IssueGateway(&key.PublicKey, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	client, err := ingress.NewGatewayClient(c.caPEM, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8}))
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func ingressGet(ctx context.Context, cfg *tls.Config, target string, header http.Header) (int, error) {
	transport := &http.Transport{TLSClientConfig: cfg}
	defer transport.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return 0, err
	}
	req.Header = header
	resp, err := (&http.Client{Transport: transport, Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, nil
}

// refusedWithoutIngress admits a session through a proxy that has no ingress credential. It
// must refuse instead of dialing the bound replica in plaintext or without verification.
func (c *preparedReadinessCheck) refusedWithoutIngress(ctx context.Context, db *pgx.Conn, authority *appdir.Gateway, owner, org, app, issuer string) {
	t := c.t
	t.Helper()
	plain, err := gateway.NewAppProxy(gateway.AppProxyConfig{Authority: authority, Authenticator: authority, GrantAuthority: authority})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(plain)
	defer server.Close()
	grant, err := c.store.IssueSessionGrant(ctx, issuer, org, app, 30)
	if err != nil {
		t.Fatal(err)
	}
	conn, res, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/v1/apps/"+app+"/sessions",
		&websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + grant.Token}}})
	if err == nil {
		_ = conn.CloseNow()
		t.Fatal("a gateway without ingress credentials reached the bound replica")
	}
	if res == nil || res.StatusCode != http.StatusBadGateway {
		t.Fatalf("gateway without ingress credentials: %v", err)
	}
	// The refused session ends without recorded upstream contact.
	deadline := time.Now().Add(10 * time.Second)
	for {
		var touched bool
		var state string
		if err := db.QueryRow(ctx, `SELECT upstream_touched,state FROM app_sessions WHERE app=$1 ORDER BY admitted_at DESC LIMIT 1`, app).Scan(&touched, &state); err != nil {
			t.Fatal(err)
		}
		if touched {
			t.Fatal("refused session recorded upstream contact")
		}
		if state == "ended" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("refused session was not released: %s", state)
		}
		time.Sleep(100 * time.Millisecond)
	}
	_ = plain.Close(ctx)
}

// lockedBuffer is subprocess output read while the process is still writing it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

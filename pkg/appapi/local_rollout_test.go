package appapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/semaphoreinf/platform/pkg/agent"
	"github.com/semaphoreinf/platform/pkg/appartifact"
	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/appsecret"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/gateway"
)

func TestLocalRolloutEchoFixture(t *testing.T) {
	mode := os.Getenv("ROLLOUT_FIXTURE_MODE")
	if mode == "" {
		t.Skip("subprocess fixture")
	}
	if mode == "fail" {
		t.Fatal("intentional startup failure")
	}
	port := os.Getenv("ROLLOUT_FIXTURE_PORT")
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/echo", func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = ws.CloseNow() }()
		for {
			kind, body, err := ws.Read(r.Context())
			if err != nil || ws.Write(r.Context(), kind, append([]byte(port+":"), body...)) != nil {
				return
			}
		}
	})
	t.Fatal(http.ListenAndServe("127.0.0.1:"+port, mux))
}

type rolloutTestAuth string

func (a rolloutTestAuth) Authenticate(_ context.Context, key string) (string, error) {
	if key != "local-rollout-fixture" {
		return "", appdir.ErrUnauthorized
	}
	return string(a), nil
}

type rolloutCloseGate struct {
	*agent.AppReplica
	beforeClose func(context.Context) error
}

func (r rolloutCloseGate) Close(ctx context.Context) error {
	if err := r.beforeClose(ctx); err != nil {
		return err
	}
	return r.AppReplica.Close(ctx)
}

func TestPgLocalRolloutAndTrafficControls(t *testing.T) {
	testPgLocalRolloutAndTrafficControls(t, nil)
}

func TestPgDockerExactImageRolloutAndTrafficControls(t *testing.T) {
	path := os.Getenv("SEMA_TEST_EXACT_IMAGE_PROOF")
	if path == "" {
		t.Skip("set SEMA_TEST_EXACT_IMAGE_PROOF to the exact echo image documents")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var proof appspec.ImageProof
	if err := json.Unmarshal(raw, &proof); err != nil {
		t.Fatal(err)
	}
	testPgLocalRolloutAndTrafficControls(t, &proof)
}

func testPgLocalRolloutAndTrafficControls(t *testing.T, proof *appspec.ImageProof) {
	t.Helper()
	store := pilotTestStore(t)
	const migrations = "../../infra/migrations/"
	if err := store.Migrate(t.Context(), migrations+"0010_app_organizations.sql", migrations+"0019_app_organization_archive.sql", migrations+"0021_app_service_key_rotation_audit.sql", migrations+"0022_app_service_key_permissions.sql",
		migrations+"0011_app_deployment_revisions.sql", migrations+"0074_org_app_delete.sql", migrations+"0075_service_key_creator.sql", migrations+"0076_org_registry_limit.sql", migrations+"0077_app_incarnations.sql", migrations+"0024_app_revision_image_identity.sql", migrations+"0012_local_rollout_workers.sql", migrations+"0030_app_replica_ingress.sql", migrations+"0056_session_reroute.sql", migrations+"0059_event_outbox.sql", migrations+"0060_console_reads.sql", migrations+"0061_event_stream.sql", migrations+"0062_app_log_batches.sql", migrations+"0064_session_measures.sql", migrations+"0025_local_startup_reports.sql",
		migrations+"0013_local_rollback.sql", migrations+"0014_local_traffic_controls.sql"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	key, _, err := store.IssueLocalIdentity(ctx, "rollout-owner", "rollout-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := store.CreateOrganization(ctx, key, "rollout")
	if err != nil {
		t.Fatal(err)
	}
	secretKey := bytes.Repeat([]byte{17}, 32)
	api, err := New(store, admin, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := api.EnableLocalOrganizations(secretKey); err != nil {
		t.Fatal(err)
	}
	handler := api.Handler()
	spec, err := appspec.Parse(echoSpec(t))
	if err != nil {
		t.Fatal(err)
	}
	spec.Env = []string{"ROLLOUT_FIXTURE_MODE=echo"}
	spec.Health.StartupTimeoutS = 3
	var resolved appspec.ResolvedImage
	var artifacts *appartifact.LocalStore
	const originalArtifact = "original-artifact"
	const promotedArtifact = "promoted-artifact"
	prepareBundle := func(candidate appspec.Spec, payload string) (appspec.Spec, string) {
		t.Helper()
		candidate.Artifacts = &appspec.ArtifactManifest{MountPath: appspec.ArtifactMountRoot, Files: []appspec.ArtifactFile{{
			Path: "weights/fixture.txt", Size: int64(len(payload)), SHA256: fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(payload))),
		}}}
		source := t.TempDir()
		if err := os.Mkdir(filepath.Join(source, "weights"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(source, "weights", "fixture.txt"), []byte(payload), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := artifacts.Prepare(ctx, org.ID, candidate, source); err != nil {
			t.Fatal(err)
		}
		prepared, err := artifacts.Verify(ctx, org.ID, candidate)
		if err != nil {
			t.Fatal(err)
		}
		return candidate, prepared
	}
	if proof == nil {
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		spec.Command = []string{exe, "-test.run=^TestLocalRolloutEchoFixture$"}
	} else {
		resolved, err = proof.Resolve(spec.Image)
		if err != nil {
			t.Fatal(err)
		}
		artifactRoot := filepath.Join(t.TempDir(), "store")
		if err := os.Mkdir(artifactRoot, 0o700); err != nil {
			t.Fatal(err)
		}
		artifacts, err = appartifact.OpenLocal(artifactRoot)
		if err != nil {
			t.Fatal(err)
		}
		spec, _ = prepareBundle(spec, originalArtifact)
		// Give each process a distinct identity in its replies, including after recycle.
		const main = `if __name__ == "__main__":`
		command := strings.Replace(spec.Command[3], main, `import errno, hashlib
original_frame = Echo.frame
rollout_generation = os.urandom(12).hex().encode()
if os.getuid() == 0:
    os.setgid(65534)
    os.setuid(65534)
with open("/semaphore/artifacts/weights/fixture.txt", "rb") as artifact_file:
    rollout_artifact = artifact_file.read()
try:
    os.mkdir("/semaphore/artifacts/write-probe")
except OSError as error:
    if error.errno != errno.EROFS:
        raise
else:
    raise RuntimeError("artifact mount allowed a write")
rollout_secret = b""
if os.environ["ROLLOUT_FIXTURE_MODE"] != "fail":
    secret_root = "/run/semaphore/secrets"
    assert os.listdir(secret_root) == ["rollout-dummy"]
    assert os.statvfs(secret_root).f_flag & os.ST_RDONLY
    with open("/proc/self/mountinfo") as mounts:
        assert any(row.split()[4] == secret_root and row.split(" - ", 1)[1].startswith("tmpfs ") for row in mounts)
    with open(secret_root + "/rollout-dummy", "rb") as secret_file:
        rollout_secret = hashlib.sha256(secret_file.read()).hexdigest().encode()
def rollout_frame(self, opcode, data):
    if opcode in (1, 2):
        data = rollout_generation + b":" + rollout_artifact + b":" + rollout_secret + b":" + data
    return original_frame(self, opcode, data)
Echo.frame = rollout_frame

`+main+`
    if os.environ["ROLLOUT_FIXTURE_MODE"] == "fail":
        os.write(2, b"discard-this-prefix:" + b"x" * (80 * 1024) + b"\n")
        raise SystemExit("intentional startup failure")`, 1)
		if command == spec.Command[3] {
			t.Fatal("echo command has no entry point")
		}
		spec.Command[3] = command
		spec.Health.StartupTimeoutS = 30
	}
	encoded := func(spec appspec.Spec) (json.RawMessage, string) {
		t.Helper()
		data, err := json.Marshal(spec)
		if err != nil {
			t.Fatal(err)
		}
		digest, err := spec.Digest()
		if err != nil {
			t.Fatal(err)
		}
		return data, digest
	}
	data, digest := encoded(spec)
	createSecret := func(value string) appdir.OrgSecretVersion {
		t.Helper()
		secret, err := store.CreateOrgSecretVersion(ctx, key, org.ID, spec.Name, "rollout-dummy", func(v appdir.OrgSecretVersion) ([]byte, error) {
			return appsecret.SealVersion(secretKey, org.ID, v.App, v.Name, v.ID, value)
		})
		if err != nil {
			t.Fatal(err)
		}
		return secret
	}
	originalSecret := createSecret("original-dummy")
	if proof != nil {
		foreign, err := store.CreateOrgSecretVersion(ctx, key, org.ID, "other", "rollout-dummy", func(v appdir.OrgSecretVersion) ([]byte, error) {
			return appsecret.SealVersion(secretKey, org.ID, v.App, v.Name, v.ID, "foreign-dummy")
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.DeployOrgAppWithImageProof(ctx, key, org.ID, spec.Name, data, digest, []string{foreign.ID}, proof); !errors.Is(err, appdir.ErrNotFound) {
			t.Fatalf("exact deployment accepted a foreign app secret version: %v", err)
		}
	}
	active, err := store.DeployOrgAppWithImageProof(ctx, key, org.ID, spec.Name, data, digest, []string{originalSecret.ID}, proof)
	if err != nil {
		t.Fatal(err)
	}
	var ports [2]int
	var listeners [2]net.Listener
	for i := range ports {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		listeners[i] = ln
		ports[i] = ln.Addr().(*net.TCPAddr).Port
		defer func() { _ = ln.Close() }()
	}
	for _, ln := range listeners {
		if err := ln.Close(); err != nil {
			t.Fatal(err)
		}
	}
	candidateMayStart := make(chan struct{})
	revokedMayStart := make(chan struct{})
	workerCtx, stopWorker := context.WithCancel(ctx)
	done := make(chan error, 1)
	var failedStarts atomic.Int32
	var starts atomic.Int32
	var firstSlot atomic.Int32
	firstSlot.Store(-1)
	var holdClose atomic.Bool
	var closeAttempts atomic.Int32
	closeStarted := make(chan struct{}, 1)
	mayClose := make(chan struct{})
	var allowClose sync.Once
	newReplica := func(ctx context.Context, slot int, organization string, candidate appspec.Spec, image *appspec.ResolvedImage, secrets appsecret.RuntimeSecretLoader) (appcontrol.ManagedReplica, error) {
		firstSlot.CompareAndSwap(-1, int32(slot))
		if int32(slot) != firstSlot.Load() {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-candidateMayStart:
			}
		}
		if len(candidate.Env) == 1 && candidate.Env[0] == "ROLLOUT_FIXTURE_MODE=fail" {
			failedStarts.Add(1)
		}
		if slices.Contains(candidate.Env, "ROLLOUT_FIXTURE_MODE=revoked") {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-revokedMayStart:
			}
		}
		starts.Add(1)
		opts := agent.AppReplicaOptions{HostPort: ports[slot], DevCommand: image == nil, ResolvedImage: image}
		if image == nil {
			if proof != nil {
				return nil, errors.New("pinned rollout bypassed exact image factory")
			}
			candidate.Port = ports[slot]
			candidate.Env = append(candidate.Env, "ROLLOUT_FIXTURE_PORT="+strconv.Itoa(ports[slot]))
		} else {
			if *image != resolved || organization != org.ID {
				return nil, errors.New("worker received a different image pin or organization")
			}
			opts.ArtifactStore, opts.Organization = artifacts, organization
			opts.LoadSecrets = secrets
			opts.Labels = map[string]string{"semaphore.verification": "core02a-rollout-20261112"}
		}
		replica, err := agent.NewAppReplica(candidate, opts)
		if err != nil {
			return nil, err
		}
		return rolloutCloseGate{replica, func(ctx context.Context) error {
			if !holdClose.Load() {
				return nil
			}
			if closeAttempts.Add(1) == 1 {
				return errors.New("fixture stop confirmation failed")
			}
			select {
			case closeStarted <- struct{}{}:
			default:
			}
			select {
			case <-mayClose:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}}, nil
	}
	directory := appdir.LocalRolloutDirectory{Store: store, App: spec.Name}
	go func() {
		done <- appdir.RunAgent(workerCtx, appdir.AgentConfig{
			Directory: directory,
			ID:        "local-rollout-test", Address: "127.0.0.1", TTL: 3 * time.Second, Tick: 20 * time.Millisecond,
			Slots: []appdir.Slot{{}, {}}, SlotPort: func(i int) int { return ports[i] },
			Reap: func(context.Context) (int, error) { return 0, nil },
			NewReplica: func(ctx context.Context, slot int, candidate appspec.Spec) (appcontrol.ManagedReplica, error) {
				return newReplica(ctx, slot, "", candidate, nil, nil)
			},
			NewExactReplica: func(ctx context.Context, slot int, organization string, candidate appspec.Spec, image appspec.ResolvedImage, secrets appsecret.RuntimeSecretLoader) (appcontrol.ManagedReplica, error) {
				return newReplica(ctx, slot, organization, candidate, &image, secrets)
			},
			LoadRuntimeSecrets: func(ctx context.Context, member appdir.Member, replica string) ([]appsecret.RuntimeSecret, error) {
				return directory.LoadReplicaRuntimeSecrets(ctx, member, replica, secretKey)
			},
			Logs: func(ctx context.Context, replica appcontrol.ManagedReplica) (string, error) {
				return replica.(rolloutCloseGate).Logs(ctx)
			},
		})
	}()
	defer func() {
		allowClose.Do(func() { close(mayClose) })
		stopWorker()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("local rollout worker shutdown: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("local rollout worker did not stop")
		}
	}()
	wait := func(label string, check func() bool) {
		t.Helper()
		deadline := time.Now().Add(time.Duration(spec.Health.StartupTimeoutS+2) * time.Second)
		for time.Now().Before(deadline) && ctx.Err() == nil {
			if check() {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s", label)
	}
	wait("active readiness", func() bool {
		status, err := store.Status(ctx, spec.Name)
		return err == nil && status.Replicas[appdir.StateReady] == 1
	})
	oldPort, newPort := ports[firstSlot.Load()], ports[1-firstSlot.Load()]
	g, err := appdir.NewGateway(ctx, appdir.GatewayConfig{Store: store, ID: "rollout-gw", TTL: time.Minute, QueueTimeout: 150 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := gateway.NewAppProxy(gateway.AppProxyConfig{
		Authority: g, Authenticator: rolloutTestAuth(org.ID), CleanupTimeout: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(proxy)
	defer server.Close()
	defer func() {
		shutdown, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		if err := proxy.Close(shutdown); err != nil {
			t.Errorf("gateway shutdown: %v", err)
		}
	}()
	dial := func() (*websocket.Conn, *http.Response, error) {
		return websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/v1/apps/echo/sessions",
			&websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer local-rollout-fixture"}}})
	}
	usageFrom := time.Now().UTC().Truncate(time.Microsecond)
	identities := make(map[*websocket.Conn]string)
	exchange := func(ws *websocket.Conn, message string, port int, artifact string) {
		t.Helper()
		if err := ws.Write(ctx, websocket.MessageText, []byte(message)); err != nil {
			t.Fatal(err)
		}
		_, response, err := ws.Read(ctx)
		identity, echoed, found := strings.Cut(string(response), ":")
		if proof != nil {
			loaded, payload, ok := strings.Cut(echoed, ":")
			if !ok || loaded != artifact {
				t.Fatalf("worker loaded %q, want %q", loaded, artifact)
			}
			fingerprint, rest, ok := strings.Cut(payload, ":")
			want := "original-dummy"
			if artifact == promotedArtifact {
				want = "rotated-dummy"
			}
			if !ok || fingerprint != fmt.Sprintf("%x", sha256.Sum256([]byte(want))) {
				t.Fatal("worker returned a fingerprint for the wrong pinned runtime secret")
			}
			echoed = rest
		}
		if err != nil || !found || echoed != message || (proof == nil && port != 0 && identity != strconv.Itoa(port)) {
			t.Fatalf("wrong worker response %q: %v", response, err)
		}
		if proof != nil {
			if len(identity) != 24 || (identities[ws] != "" && identities[ws] != identity) {
				t.Fatalf("connection changed or lost its worker process identity: %q", identity)
			}
			for other, seen := range identities {
				if other != ws && seen == identity {
					t.Fatalf("new session reused worker process %q", identity)
				}
			}
			identities[ws] = identity
		}
	}
	old, oldUpgrade, err := dial()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = old.CloseNow() }()
	exchange(old, "before", oldPort, originalArtifact)
	if proof != nil {
		out, err := exec.CommandContext(ctx, "docker", "ps", "--quiet", "--filter", "label=semaphore.verification=core02a-rollout-20261112", "--filter", "label=semaphore.replica").Output()
		ids := strings.Fields(string(out))
		if err != nil || len(ids) != 1 {
			t.Fatalf("could not identify the exact workload for the secret metadata check: %v", err)
		}
		out, err = exec.CommandContext(ctx, "docker", "inspect", "--format", "{{json .Config.Env}} {{json .Config.Cmd}} {{.HostConfig.LogConfig.Type}}", ids[0]).Output()
		if err != nil || bytes.Contains(out, []byte("original-dummy")) || !strings.HasSuffix(strings.TrimSpace(string(out)), " none") {
			t.Fatal("local secret appeared in container metadata or persistent logging was enabled")
		}
	}

	secret := createSecret("rotated-dummy")
	if proof != nil {
		spec, _ = prepareBundle(spec, promotedArtifact)
		data, digest = encoded(spec)
	}
	candidate, err := store.StageOrgDeploymentWithImageProof(ctx, key, org.ID, spec.Name, "promoted-candidate", data, digest, []string{secret.ID}, proof)
	if err != nil {
		t.Fatal(err)
	}
	promote := "/v1/orgs/" + org.ID + "/apps/echo/deployments/" + candidate.ID + "/promote"
	if code, _, body := call(t, handler, http.MethodPost, promote, key, nil); code != http.StatusConflict {
		t.Fatalf("premature promotion returned %d: %s", code, body)
	}
	close(candidateMayStart)
	wait("candidate readiness", func() bool {
		op, err := store.OrgDeployment(ctx, key, org.ID, spec.Name, candidate.ID)
		return err == nil && op.State == "staged" && op.CandidateReady
	})
	overflow, response, err := dial()
	if overflow != nil {
		_ = overflow.CloseNow()
	}
	if err == nil || response == nil || response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("unpromoted ready candidate admitted traffic: %v, %v", response, err)
	}
	_ = response.Body.Close()
	if code, _, body := call(t, handler, http.MethodPost, promote, key, nil); code != http.StatusOK {
		t.Fatalf("promotion returned %d: %s", code, body)
	}
	promotedAt := time.Now().UTC()
	newApp, err := store.OrgApp(ctx, key, org.ID, spec.Name)
	if err != nil || newApp.ActiveRevision != candidate.RevisionID || newApp.ActiveRevision == active.ActiveRevision ||
		newApp.Version != active.Version+1 || len(newApp.SecretVersions) != 1 || newApp.SecretVersions[0] != secret.ID {
		t.Fatalf("unexpected promoted registry: %+v %v", newApp, err)
	}
	current, candidateUpgrade, err := dial()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = current.CloseNow() }()
	exchange(current, "new", newPort, promotedArtifact)
	exchange(old, "still-pinned", oldPort, originalArtifact)
	if err := old.Close(websocket.StatusNormalClosure, ""); err != nil {
		t.Fatal(err)
	}
	wait("old worker listener closed", func() bool {
		c, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(oldPort)), 50*time.Millisecond)
		if err != nil {
			return true
		}
		_ = c.Close()
		return false
	})
	startupFailure := func(op appdir.OrgDeployment, phase appcontrol.StartupPhase, reason string) appdir.StartupFailure {
		t.Helper()
		wait("failed candidate settled", func() bool {
			status, err := store.OrgDeployment(ctx, key, org.ID, spec.Name, op.ID)
			return err == nil && status.State == "failed"
		})
		status, err := store.OrgDeployment(ctx, key, org.ID, spec.Name, op.ID)
		if err != nil || status.StartupFailure == nil || status.StartupFailure.Phase != phase ||
			status.StartupFailure.Reason != reason || status.StartupFailure.FailedAt.IsZero() {
			t.Fatalf("unexpected startup report: %+v %v", status.StartupFailure, err)
		}
		report := *status.StartupFailure
		wait("failed worker removed", func() bool {
			dir := appdir.LocalRolloutDirectory{Store: store, App: spec.Name}
			rows, err := dir.Replicas(ctx, appdir.Member{ID: "local-rollout-test", Epoch: 1})
			return err == nil && slices.ContainsFunc(rows, func(row appdir.Replica) bool {
				return row.ID == report.ReplicaID && row.State == appdir.StateRemoved
			})
		})
		return report
	}

	if proof != nil {
		broken, prepared := prepareBundle(spec, "verified-but-corrupted")
		filename := filepath.Join(prepared, "weights", "fixture.txt")
		if err := os.Chmod(filename, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filename, []byte("VERIFIED-BUT-CORRUPTED"), 0o600); err != nil {
			t.Fatal(err)
		}
		brokenData, brokenDigest := encoded(broken)
		brokenOp, err := store.StageOrgDeploymentWithImageProof(ctx, key, org.ID, spec.Name, "corrupt-artifact", brokenData, brokenDigest, nil, proof)
		if err != nil {
			t.Fatal(err)
		}
		startupFailure(brokenOp, appcontrol.StartupArtifacts, "phase_failed")
		exchange(current, "survived-corrupt-artifact", newPort, promotedArtifact)

		revokedSecret := createSecret("revoked-dummy")
		revoked := spec
		revoked.Env = []string{"ROLLOUT_FIXTURE_MODE=revoked"}
		revokedData, revokedDigest := encoded(revoked)
		revokedOp, err := store.StageOrgDeploymentWithImageProof(ctx, key, org.ID, spec.Name, "revoke-before-start", revokedData, revokedDigest, []string{revokedSecret.ID}, proof)
		if err != nil {
			t.Fatal(err)
		}
		disablePath := "/v1/orgs/" + org.ID + "/apps/echo/secret-versions/" + revokedSecret.ID + "/disable"
		for range 2 {
			if code, _, body := call(t, handler, http.MethodPost, disablePath, key, nil); code != http.StatusOK {
				t.Fatalf("disable returned %d: %s", code, body)
			}
		}
		close(revokedMayStart)
		startupFailure(revokedOp, appcontrol.StartupSecrets, "phase_failed")
		exchange(current, "survived-disabled-candidate", newPort, promotedArtifact)
	}
	spec.Env = []string{"ROLLOUT_FIXTURE_MODE=fail"}
	data, digest = encoded(spec)
	failing, err := store.StageOrgDeploymentWithImageProof(ctx, key, org.ID, spec.Name, "fail-start", data, digest, nil, proof)
	if err != nil {
		t.Fatal(err)
	}
	report := startupFailure(failing, appcontrol.StartupApplication, "process_exited")
	stillActive, err := store.OrgApp(ctx, key, org.ID, spec.Name)
	if err != nil || stillActive.ActiveRevision != newApp.ActiveRevision || stillActive.DesiredRevision != newApp.ActiveRevision ||
		failedStarts.Load() != 1 {
		t.Fatalf("failed start changed serving state or retried: %+v %v (%d starts)", stillActive, err, failedStarts.Load())
	}
	exchange(current, "survived-failure", newPort, promotedArtifact)

	root := "/v1/orgs/" + org.ID + "/apps/echo"
	if proof != nil {
		appsOnly, err := store.IssueOrgServiceKey(ctx, key, org.ID, "startup-apps", []string{appdir.OrgReadApps}, 60)
		if err != nil {
			t.Fatal(err)
		}
		logsOnly, err := store.IssueOrgAppReadKey(ctx, key, org.ID, spec.Name, "startup-logs", []string{appdir.OrgReadLogs}, 60)
		if err != nil {
			t.Fatal(err)
		}
		revisionPath := root + "/revisions/" + failing.RevisionID
		code, _, body := call(t, handler, http.MethodGet, revisionPath, appsOnly.Token, nil)
		if code != http.StatusOK || !strings.Contains(body, report.ReplicaID) || strings.Contains(body, `"tail"`) {
			t.Fatalf("revision should show safe metadata only: HTTP %d", code)
		}
		if code, _, _ := call(t, handler, http.MethodGet, revisionPath+"/startup-log", appsOnly.Token, nil); code != http.StatusForbidden {
			t.Fatalf("apps-only key read startup output: HTTP %d", code)
		}
		code, env, _ := call(t, handler, http.MethodGet, revisionPath+"/startup-log", logsOnly.Token, nil)
		if code != http.StatusOK {
			t.Fatalf("app-scoped logs key could not read startup output: HTTP %d", code)
		}
		log := env.Data.(map[string]any)
		tail, _ := log["tail"].(string)
		if log["replica_id"] != report.ReplicaID || len(tail) != appcontrol.MaxReplicaLogBytes ||
			!strings.HasSuffix(tail, "intentional startup failure\n") || strings.Contains(tail, "discard-this-prefix:") {
			t.Fatalf("startup output did not retain the expected bounded tail: %d bytes", len(tail))
		}
		wrongApp := "/v1/orgs/" + org.ID + "/apps/other/revisions/" + failing.RevisionID + "/startup-log"
		if code, _, _ := call(t, handler, http.MethodGet, wrongApp, logsOnly.Token, nil); code != http.StatusNotFound {
			t.Fatalf("app-scoped log key reached another app: HTTP %d", code)
		}
	}
	rollback := func(source, requestKey string, h http.Handler, want int) appdir.OrgDeployment {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, root+"/revisions/"+source+"/rollback", nil)
		r.Header.Set("Authorization", "Bearer "+key)
		r.Header.Set("Idempotency-Key", requestKey)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("rollback returned %d, want %d: %s", w.Code, want, w.Body)
		}
		var response struct{ Data appdir.OrgDeployment }
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if want == http.StatusAccepted && w.Header().Get("Location") != root+"/deployments/"+response.Data.ID {
			t.Fatal("missing rollback operation Location")
		}
		return response.Data
	}
	rollback(failing.RevisionID, "failed-source", handler, http.StatusNotFound)
	rollback(newApp.ActiveRevision, "already-active", handler, http.StatusConflict)
	op := rollback(active.ActiveRevision, "restore-original", handler, http.StatusAccepted)
	staged, err := store.OrgApp(ctx, key, org.ID, spec.Name)
	if err != nil || staged.ActiveRevision != candidate.RevisionID || staged.DesiredRevision != op.RevisionID ||
		op.RevisionID == active.ActiveRevision || op.RollbackSource != active.ActiveRevision {
		t.Fatalf("unexpected staged rollback: %+v, %+v, %v", op, staged, err)
	}
	// Rebuild the HTTP controller while retaining the directory and live workers.
	restarted, err := New(store, admin, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := restarted.EnableLocalOrganizations(secretKey); err != nil {
		t.Fatal(err)
	}
	handler = restarted.Handler()
	if retry := rollback(active.ActiveRevision, "restore-original", handler, http.StatusAccepted); retry.ID != op.ID {
		t.Fatalf("rollback retry created a second operation: %+v", retry)
	}
	rollback(newApp.ActiveRevision, "restore-original", handler, http.StatusConflict)
	wait("rollback readiness", func() bool {
		ready, err := store.OrgDeployment(ctx, key, org.ID, spec.Name, op.ID)
		return err == nil && ready.State == "staged" && ready.CandidateReady
	})
	if code, _, body := call(t, handler, http.MethodPost, root+"/deployments/"+op.ID+"/promote", key, nil); code != http.StatusOK {
		t.Fatalf("rollback promotion returned %d: %s", code, body)
	}
	rolledBackAt := time.Now().UTC()
	restored, err := store.OrgApp(ctx, key, org.ID, spec.Name)
	if err != nil || restored.ActiveRevision != op.RevisionID || restored.SpecSHA256 != active.SpecSHA256 ||
		restored.Version != newApp.Version+1 || !slices.Equal(restored.SecretVersions, active.SecretVersions) {
		t.Fatalf("rollback did not restore the exact configuration: %+v %v", restored, err)
	}
	restoredSession, restoredUpgrade, err := dial()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = restoredSession.CloseNow() }()
	exchange(restoredSession, "restored", oldPort, originalArtifact)
	exchange(current, "pinned-through-rollback", newPort, promotedArtifact)
	if err := current.Close(websocket.StatusNormalClosure, ""); err != nil {
		t.Fatal(err)
	}
	wait("superseded worker listener closed", func() bool {
		c, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(newPort)), 50*time.Millisecond)
		if err != nil {
			return true
		}
		_ = c.Close()
		return false
	})

	setTraffic := func(action, token string, want int) map[string]any {
		t.Helper()
		code, env, body := call(t, handler, http.MethodPost, root+"/"+action, token, nil)
		if code != want {
			t.Fatalf("%s returned %d, want %d: %s", action, code, want, body)
		}
		if code == http.StatusOK || code == http.StatusAccepted {
			return env.Data.(map[string]any)
		}
		return nil
	}
	assertRefused := func(reason string) {
		t.Helper()
		conn, response, err := dial()
		if conn != nil {
			_ = conn.CloseNow()
		}
		if err == nil || response == nil || response.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("expected %q refusal, got %v, %v", reason, response, err)
		}
		defer func() { _ = response.Body.Close() }()
		body, err := io.ReadAll(response.Body)
		if err != nil || strings.TrimSpace(string(body)) != reason {
			t.Fatalf("wrong refusal %q: %v", body, err)
		}
	}
	readOnly, err := store.IssueOrgServiceKey(ctx, key, org.ID, "traffic-reader", []string{appdir.OrgReadApps}, 60)
	if err != nil {
		t.Fatal(err)
	}
	setTraffic("pause", readOnly.Token, http.StatusForbidden)
	paused := setTraffic("pause", key, http.StatusOK)
	if paused["traffic_phase"] != "paused" || paused["open_sessions"] != float64(1) || paused["ready_replicas"] != float64(1) {
		t.Fatalf("unexpected paused app: %v", paused)
	}
	assertRefused(appcontrol.ErrAppPaused.Error())
	exchange(restoredSession, "still-live-during-pause", oldPort, originalArtifact)
	if err := restoredSession.Close(websocket.StatusNormalClosure, ""); err != nil {
		t.Fatal(err)
	}
	wait("warm paused capacity", func() bool {
		app, err := store.OrgApp(ctx, key, org.ID, spec.Name)
		return err == nil && app.TrafficPhase == "paused" && app.OpenSessions == 0 && app.ReadyReplicas == 1
	})
	if resumed := setTraffic("resume", key, http.StatusOK); resumed["traffic_phase"] != "serving" {
		t.Fatalf("paused worker was not ready to resume: %v", resumed)
	}
	draining, _, err := dial()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = draining.CloseNow() }()
	exchange(draining, "before-suspend", oldPort, originalArtifact)
	holdClose.Store(true)
	startsBeforeSuspend := starts.Load()
	suspended := setTraffic("suspend", key, http.StatusAccepted)
	if suspended["traffic_phase"] != "draining" || suspended["open_sessions"] != float64(1) {
		t.Fatalf("unexpected suspension start: %v", suspended)
	}
	assertRefused(appcontrol.ErrAppSuspended.Error())
	setTraffic("resume", key, http.StatusConflict)
	exchange(draining, "still-live-during-suspend", oldPort, originalArtifact)
	if err := draining.Close(websocket.StatusNormalClosure, ""); err != nil {
		t.Fatal(err)
	}
	select {
	case <-closeStarted:
	case <-ctx.Done():
		t.Fatal("worker did not start closing after drain")
	}
	if closeAttempts.Load() != 2 {
		t.Fatal("worker did not retry the failed stop confirmation")
	}
	if pending := setTraffic("suspend", key, http.StatusAccepted); pending["traffic_phase"] != "cleanup_pending" || pending["open_sessions"] != float64(0) {
		t.Fatalf("reported released capacity before stop confirmation: %v", pending)
	}
	setTraffic("resume", key, http.StatusConflict)
	allowClose.Do(func() { close(mayClose) })
	wait("confirmed suspension", func() bool {
		app, err := store.OrgApp(ctx, key, org.ID, spec.Name)
		return err == nil && app.TrafficPhase == "suspended" && app.ReadyReplicas == 0
	})
	for _, port := range ports {
		if c, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 50*time.Millisecond); err == nil {
			_ = c.Close()
			t.Fatalf("worker on port %d still listened after confirmed suspension", port)
		}
	}
	assertRefused(appcontrol.ErrAppSuspended.Error())
	if starts.Load() != startsBeforeSuspend {
		t.Fatal("suspended app started another worker")
	}
	if resumed := setTraffic("resume", key, http.StatusAccepted); resumed["traffic_phase"] != "warming" {
		t.Fatalf("cold resume should initially show warming: %v", resumed)
	}
	wait("resumed worker ready", func() bool {
		app, err := store.OrgApp(ctx, key, org.ID, spec.Name)
		return err == nil && app.TrafficPhase == "serving" && app.ActiveRevision == op.RevisionID
	})
	afterResume, _, err := dial()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = afterResume.CloseNow() }()
	exchange(afterResume, "after-cold-resume", 0, originalArtifact)
	if starts.Load() != startsBeforeSuspend+1 {
		t.Fatal("cold resume did not start exactly one replacement worker")
	}
	archivePath := "/v1/orgs/" + org.ID + "/archive"
	archive := func(method, token string, want int) map[string]any {
		t.Helper()
		code, env, body := call(t, handler, method, archivePath, token, nil)
		if code != want {
			t.Fatalf("archive %s returned %d, want %d: %s", method, code, want, body)
		}
		if code == http.StatusOK || code == http.StatusAccepted {
			return env.Data.(map[string]any)
		}
		return nil
	}
	archive(http.MethodPost, readOnly.Token, http.StatusForbidden)
	requested := archive(http.MethodPost, key, http.StatusAccepted)
	if requested["phase"] != "draining" || requested["open_sessions"] != float64(1) {
		t.Fatalf("archive did not drain active session: %v", requested)
	}
	if retry := archive(http.MethodPost, key, http.StatusAccepted); retry["requested_at"] != requested["requested_at"] {
		t.Fatalf("retry changed the archive request: %v", retry)
	}
	setTraffic("resume", key, http.StatusConflict)
	assertRefused(appcontrol.ErrAppSuspended.Error())
	if err := afterResume.Write(ctx, websocket.MessageText, []byte("while-archiving")); err != nil {
		t.Fatal(err)
	}
	if _, reply, err := afterResume.Read(ctx); err != nil || !strings.HasSuffix(string(reply), ":while-archiving") {
		t.Fatalf("draining worker response %q: %v", reply, err)
	}
	sweepCtx, stopSweeper := context.WithCancel(ctx)
	swept := make(chan struct{})
	go func() {
		defer close(swept)
		api.RunSweeper(sweepCtx, 20*time.Millisecond)
	}()
	defer func() { stopSweeper(); <-swept }()
	if err := afterResume.Close(websocket.StatusNormalClosure, ""); err != nil {
		t.Fatal(err)
	}
	wait("automatic archive after worker shutdown", func() bool {
		status := archive(http.MethodGet, key, http.StatusOK)
		return status["phase"] == "archived" && status["archived_at"] != nil
	})
	for _, port := range ports {
		if c, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 50*time.Millisecond); err == nil {
			_ = c.Close()
			t.Fatalf("worker on port %d still listened after archive", port)
		}
	}
	if retry := archive(http.MethodPost, key, http.StatusOK); retry["phase"] != "archived" || retry["requested_at"] != requested["requested_at"] {
		t.Fatalf("completed archive could not be retried: %v", retry)
	}
	if starts.Load() != startsBeforeSuspend+1 {
		t.Fatal("archive started another worker")
	}
	wait("five metered WebSocket sessions", func() bool {
		code, env, _ := call(t, handler, http.MethodGet, "/v1/orgs/"+org.ID+"/usage?app=echo", key, nil)
		if code != http.StatusOK {
			return false
		}
		apps := env.Data.(map[string]any)["apps"].([]any)
		return len(apps) == 1 && apps[0].(map[string]any)["sessions"] == float64(5)
	})

	usage, err := store.OrgUsageWindow(ctx, key, org.ID, spec.Name, usageFrom, time.Now().UTC().Truncate(time.Microsecond).Add(time.Microsecond))
	if err != nil {
		t.Fatal(err)
	}
	bySession := make(map[string]appdir.OrgUsageSession, len(usage.Sessions))
	for _, row := range usage.Sessions {
		if _, exists := bySession[row.SessionID]; exists {
			t.Fatalf("duplicate usage for %s", row.SessionID)
		}
		bySession[row.SessionID] = row
	}
	pin := func(upgrade *http.Response, revision string) appdir.OrgUsageSession {
		t.Helper()
		id := upgrade.Header.Get("X-Semaphore-Session-ID")
		row, ok := bySession[id]
		if id == "" || !ok || row.Revision != revision || row.ReplicaID == "" {
			t.Fatalf("WebSocket %q: expected one usage row for revision %s, got %+v", id, revision, row)
		}
		return row
	}
	originalUsage := pin(oldUpgrade, active.ActiveRevision)
	candidateUsage := pin(candidateUpgrade, newApp.ActiveRevision)
	restoredUsage := pin(restoredUpgrade, restored.ActiveRevision)
	if !originalUsage.StartedAt.Before(promotedAt) || !originalUsage.EndedAt.After(promotedAt) ||
		candidateUsage.StartedAt.Before(promotedAt) || !candidateUsage.StartedAt.Before(rolledBackAt) ||
		!candidateUsage.EndedAt.After(rolledBackAt) || restoredUsage.StartedAt.Before(rolledBackAt) {
		t.Fatal("the metered sessions do not span their expected revision transitions")
	}
	if out := os.Getenv("SEMA_PLAN28_ROLLOUT_OUT"); out != "" {
		record := struct {
			PromotedAt   time.Time              `json:"promoted_at"`
			RolledBackAt time.Time              `json:"rolled_back_at"`
			Original     appdir.OrgUsageSession `json:"original"`
			Candidate    appdir.OrgUsageSession `json:"candidate"`
			Restored     appdir.OrgUsageSession `json:"restored"`
		}{promotedAt, rolledBackAt, originalUsage, candidateUsage, restoredUsage}
		data, err := json.MarshalIndent(record, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(out, append(data, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

package main

// This opt-in rehearsal uses an isolated Linux Docker daemon with userns remap.
// Host identity is a local fixture, never evidence of provider image/NIC identity.
import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/jackc/pgx/v5"
	"github.com/semaphoreinf/platform/pkg/agent"
	"github.com/semaphoreinf/platform/pkg/appapi"
	"github.com/semaphoreinf/platform/pkg/appartifact"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/ingress"
	"github.com/semaphoreinf/platform/pkg/sharedhost"
)

type rehearsalHostVerifier struct {
	key   []byte
	ref   string
	calls atomic.Int32
}

func (v *rehearsalHostVerifier) VerifyHost(_ context.Context, q appdir.HostChallenge, proof string) (appdir.HostIdentity, error) {
	m := hmac.New(sha256.New, v.key)
	m.Write(q.Binding())
	want := hex.EncodeToString(m.Sum(nil))
	if q.Ref != v.ref || !hmac.Equal([]byte(proof), []byte(want)) {
		return appdir.HostIdentity{}, appdir.ErrUnauthorized
	}
	v.calls.Add(1)
	return appdir.HostIdentity{Ref: q.Ref, Profile: q.Profile, Placement: q.Placement, PrivateHost: "172.17.0.1"}, nil
}

type rehearsalNoObjects struct{}

func (rehearsalNoObjects) Do(*http.Request) (*http.Response, error) {
	return nil, errors.New("weights-free rehearsal must not request object storage")
}

type rehearsalControl struct {
	*appapi.HostClient
	t *testing.T
}

func (c rehearsalControl) Delegate(ctx context.Context, a appdir.HostAssignment) (appapi.HostDelegation, error) {
	d, err := c.HostClient.Delegate(ctx, a)
	if err != nil {
		c.t.Logf("local fixture delegation: %v", err)
	} else if _, e := appapi.ValidateHostDelegation(d, c.Credential()); e != nil {
		c.t.Logf("local fixture delegation validation: %v", e)
	}
	return d, err
}

type rehearsalRuntime struct {
	*sharedAllocationRuntime
	t *testing.T
}

func (r rehearsalRuntime) Run(ctx context.Context, d appapi.HostDelegation) error {
	err := r.sharedAllocationRuntime.Run(ctx, d)
	if err != nil && ctx.Err() == nil {
		r.t.Logf("local fixture runtime: %v", err)
	}
	return err
}

func TestLinuxSharedHostSuccessiveAllocations(t *testing.T) {
	if os.Getenv("SEMA_SHARED_HOST_REHEARSAL") != "1" {
		t.Skip("opt-in isolated Linux Docker/PostgreSQL rehearsal")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	docker := func(args ...string) []byte {
		t.Helper()
		out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker %s: %v\n%s", args[0], err, out)
		}
		return out
	}
	if _, err := verifyWorkerRuntime(ctx, nil); err != nil {
		t.Fatal(err)
	}
	// Record the actual nested daemon identity; no provider is contacted or created.
	ref := strings.TrimSpace(string(docker("info", "--format", "{{.ID}}")))
	conn, err := pgx.Connect(ctx, os.Getenv("SEMA_TEST_PG"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	schema := fmt.Sprintf("warm_host_%d", time.Now().UnixNano())
	if _, err = conn.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	defer conn.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
	dsn := os.Getenv("SEMA_TEST_PG") + "&search_path=" + schema
	store, err := appdir.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	paths := strings.Split(defaultAppMigrations, ",")
	for i := range paths {
		paths[i] = filepath.Join("../..", paths[i])
	}
	if err = store.Migrate(ctx, paths...); err != nil {
		t.Fatal(err)
	}
	owner, _, err := store.IssueLocalIdentity(ctx, "warm-owner", "warm@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := store.CreateOrganization(ctx, owner, "Local warm host")
	if err != nil {
		t.Fatal(err)
	}
	spec, err := appspec.Load("../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	var proof appspec.ImageProof
	raw, err := os.ReadFile("../../apps/starters/websocket/image-proof.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(raw, &proof); err != nil {
		t.Fatal(err)
	}
	spec.Image = fmt.Sprintf("python@sha256:%x", sha256.Sum256(proof.Root))
	spec.Name = "warm-echo"
	// Health is immediately available, but serving requires an app-owned warm-up
	// in each fresh process. Keep this fixture override out of production apps.
	spec.Warmup = &appspec.Warmup{Path: "/warmup", TimeoutS: 5}
	spec.Command[3] = strings.Replace(spec.Command[3], `self.send_header("X-Echo-Instance", INSTANCE)`, `self.send_header("X-Echo-Instance", INSTANCE)
        self.send_header("X-Echo-Warmed", str(getattr(Echo, "warmed", False)))`, 1)
	spec.Command[3] = strings.Replace(spec.Command[3], "    def do_POST(self):\n", `    def do_POST(self):
        if self.path == "/warmup":
            Echo.warmed = True
            return self.reply(204, b"")
        if not getattr(Echo, "warmed", False):
            return self.reply(503, b"not warmed")
`, 1)
	spec.Process = &appspec.Process{Strict: true}
	spec.Resources = &appspec.Resources{CPUMilli: 1000, MemoryBytes: 1 << 30, DiskBytes: 1 << 30}
	raw, err = json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := spec.Digest()
	if err != nil {
		t.Fatal(err)
	}
	deployed, err := store.DeployOrgAppWithImageProof(ctx, owner, org.ID, spec.Name, raw, digest, nil, &proof)
	if err != nil {
		t.Fatal(err)
	}
	cfg := appdir.HostPoolConfig{Pool: "rehearsal", Provider: "fixture", PhysicalProfile: "fixture:" + strings.Repeat("c", 64), Placement: "local/linux", DefaultResources: appdir.HostResources{CPUMilli: 1000, MemoryBytes: 1 << 30, DiskBytes: 1 << 30}, PortStart: 24000, PortEnd: 24031}
	provider, err := appdir.NewHostPoolProvider(store, cfg)
	if err != nil {
		t.Fatal(err)
	}
	alloc, err := appdir.NewAllocator(ctx, appdir.AllocatorConfig{Store: store, Provider: provider, Cluster: "warm", ID: "warm-controller", TTL: 5 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	sha, err := fileSHA256(exe)
	if err != nil {
		t.Fatal(err)
	}
	hostSpec := appdir.HostSpec{ID: "local-host", Pool: cfg.Pool, Organization: org.ID, Provider: cfg.Provider, Profile: cfg.PhysicalProfile, Placement: cfg.Placement, Resources: appdir.HostResources{CPUMilli: 2000, MemoryBytes: 2 << 30, DiskBytes: 4 << 30}, LaunchConfigSHA256: strings.Repeat("e", 64), AgentSHA256: sha}
	host, err := store.CreateHostIntent(ctx, alloc.Member(), hostSpec, appdir.HostLimits{Machines: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err = store.MarkHostCreateIssued(ctx, alloc.Member(), hostSpec.ID); err != nil {
		t.Fatal(err)
	}
	if err = store.ObserveHostCreated(ctx, alloc.Member(), hostSpec.ID, ref, ""); err != nil {
		t.Fatal(err)
	}
	authority, ca, _, err := ingress.GenerateAuthority(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := authority.IssueGateway(&key.PublicKey, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	pk, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	t.Setenv("SEMA_GATEWAY_INGRESS_CA", write("ca.pem", ca))
	t.Setenv("SEMA_GATEWAY_INGRESS_CERT", write("gw.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert})))
	t.Setenv("SEMA_GATEWAY_INGRESS_KEY", write("gw.key", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pk})))
	gateway, err := gatewayIngressClient()
	if err != nil {
		t.Fatal(err)
	}
	defer gateway.Close()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	linkAddr := listener.Addr().String()
	listener.Close()
	stopLinks, err := startGatewayLinks(ctx, store, gateway, workerPathConfig{mode: workerPathLink, listen: linkAddr})
	if err != nil {
		t.Fatal(err)
	}
	defer stopLinks()
	api, err := appapi.New(store, strings.Repeat("a", 32), bytes.Repeat([]byte{3}, 32), nil)
	if err != nil {
		t.Fatal(err)
	}
	// Hosted worker routes keep their real configuration gates. Discovery is a
	// local TLS fixture; authentication and provider identity are not qualified here.
	issuer := httptest.NewUnstartedServer(nil)
	issuerURL := "https://" + issuer.Listener.Addr().String()
	issuer.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.well-known/openid-configuration" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"issuer": issuerURL, "authorization_endpoint": issuerURL + "/authorize", "token_endpoint": issuerURL + "/token", "jwks_uri": issuerURL + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"}, "code_challenge_methods_supported": []string{"S256"}})
	})
	issuer.StartTLS()
	defer issuer.Close()
	previous := http.DefaultTransport
	http.DefaultTransport = issuer.Client().Transport
	defer func() { http.DefaultTransport = previous }()
	if err = api.EnableHostedOrganizations(ctx, appapi.OIDCConfig{Issuer: issuerURL, Origin: "https://local-rehearsal.invalid", ClientID: "local-rehearsal", ClientSecret: "local-fixture-only"}, bytes.Repeat([]byte{4}, 32)); err != nil {
		t.Fatal(err)
	}
	// No artifacts are declared. A rejecting transport proves this path never uses storage.
	objects, err := appartifact.NewObjectStore(s3.New(s3.Options{HTTPClient: rehearsalNoObjects{}}), "unused-local-fixture")
	if err != nil {
		t.Fatal(err)
	}
	if err = api.EnableHostedArtifactUploads(objects); err != nil {
		t.Fatal(err)
	}
	if err = api.EnableWorkerIngress(authority); err != nil {
		t.Fatal(err)
	}
	verifier := &rehearsalHostVerifier{key: bytes.Repeat([]byte{5}, 32), ref: ref}
	if err = api.EnableHostEnrollment(verifier); err != nil {
		t.Fatal(err)
	}
	if err = api.EnableWorkerLinkGateways([]string{linkAddr}); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(api.Handler())
	defer server.Close()
	// Runtime clients use the system HTTP transport. Trust only this fixture's CA.
	http.DefaultTransport = server.Client().Transport
	client, err := appapi.NewHostClient(server.URL, hostSpec.ID, appapi.HostClientOptions{HTTP: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	inventory := appdir.HostInventory{LaunchConfigSHA256: hostSpec.LaunchConfigSHA256, AgentSHA256: sha, Resources: hostSpec.Resources, Devices: []string{}, IdleMemoryMiB: map[string]int{}}
	prove := func(_ context.Context, q appdir.HostChallenge) (string, error) {
		m := hmac.New(sha256.New, verifier.key)
		m.Write(q.Binding())
		return hex.EncodeToString(m.Sum(nil)), nil
	}
	if err = client.Enroll(ctx, appapi.HostBootstrap{Host: hostSpec.ID, Epoch: host.Epoch, Ref: ref, Profile: hostSpec.Profile, Placement: hostSpec.Placement, Inventory: inventory}, prove, 20*time.Second); err != nil {
		t.Fatal(err)
	}
	original := client.Credential()
	verificationCalls := verifier.calls.Load()
	runtime := &sharedAllocationRuntime{control: client, base: server.URL, root: dir, ttl: 20 * time.Second, inventory: inventory}
	runCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		done <- sharedhost.Run(runCtx, sharedhost.Config{Control: rehearsalControl{client, t}, Runtime: rehearsalRuntime{runtime, t}, TTL: 20 * time.Second, Poll: time.Second, CleanupTimeout: 30 * time.Second, StopTimeout: 30 * time.Second, MaxAssignments: 4, ParallelStarts: 2, Observe: func(id, op string, err error) {
			if err != nil {
				t.Logf("%s %s: %v", id, op, err)
			}
		}})
	}()
	defer func() {
		stop()
		select {
		case <-done:
		case <-time.After(35 * time.Second):
			t.Error("manager did not stop")
		}
		cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		agent.ReapLabelled(cleanup, "docker", "semaphore.host", hostSpec.ID)
		agent.ReapSecretVolumes(cleanup, "docker", "semaphore.host", hostSpec.ID)
		agent.ReapEgressNetworks(cleanup, "docker", "semaphore.host", hostSpec.ID)
	}()
	wait := func(what string, f func() bool) {
		t.Helper()
		deadline := time.Now().Add(45 * time.Second)
		for !f() {
			if time.Now().After(deadline) {
				t.Fatalf("timed out: %s", what)
			}
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-time.After(100 * time.Millisecond):
			}
		}
	}
	var assignments []appdir.HostAssignment
	instances := map[string]bool{}
	var effective []any
	for n := 0; n < 2; n++ {
		allocation, err := alloc.AllocatePreparedRevision(ctx, org.ID, spec.Name, deployed.ActiveRevision, 2)
		if err != nil || allocation.State != appdir.AllocRunning {
			t.Fatalf("allocation %d: %+v %v", n, allocation, err)
		}
		var a appdir.HostAssignment
		wait("running assignment", func() bool {
			_, rows, e := store.ReadHostAssignments(ctx, alloc.Member(), hostSpec.ID)
			if e != nil {
				t.Fatal(e)
			}
			for _, r := range rows {
				if r.Allocation == allocation.ID {
					a = r
					return r.State == "running"
				}
			}
			return false
		})
		assignments = append(assignments, a)
		// Actual Docker receipts are bounded and contain no credentials in this weights-free app.
		inspected := docker("inspect", a.ContainerName)
		var receipts []struct {
			Config     struct{ Env []string }
			HostConfig struct {
				NanoCpus, Memory, MemorySwap, PidsLimit, ShmSize int64
				ReadonlyRootfs                                   bool
				Tmpfs                                            map[string]string
				DeviceRequests                                   []json.RawMessage
			}
			NetworkSettings struct{ Networks map[string]json.RawMessage }
		}
		if err = json.Unmarshal(inspected, &receipts); err != nil || len(receipts) != 1 {
			t.Fatal("inspection", err)
		}
		got := receipts[0]
		limits, err := sharedContainerLimits(a, spec)
		if err != nil {
			t.Fatal(err)
		}
		if got.HostConfig.NanoCpus != int64(limits.CPUs*1e9) || got.HostConfig.Memory != int64(limits.MemoryMB)<<20 || got.HostConfig.MemorySwap != got.HostConfig.Memory || got.HostConfig.PidsLimit != int64(limits.PIDs) || !got.HostConfig.ReadonlyRootfs || len(got.HostConfig.Tmpfs) == 0 || len(got.HostConfig.DeviceRequests) != 0 || len(got.NetworkSettings.Networks) != 1 {
			t.Fatalf("effective resource/isolation mismatch: %+v", got)
		}
		if strings.Contains(strings.Join(got.Config.Env, "\n"), original.Token) {
			t.Fatal("host credential entered workload environment")
		}
		cgroups := strings.TrimSpace(string(docker("exec", a.ContainerName, "sh", "-ec", "cat /sys/fs/cgroup/cpu.max /sys/fs/cgroup/memory.max /sys/fs/cgroup/pids.max /proc/self/uid_map")))
		lines := strings.Split(cgroups, "\n")
		if len(lines) < 4 {
			t.Fatal("missing effective cgroup/UID-map evidence")
		}
		cpu := strings.Fields(lines[0])
		if len(cpu) != 2 {
			t.Fatal("unbounded CPU cgroup")
		}
		quota, e1 := strconv.ParseInt(cpu[0], 10, 64)
		period, e2 := strconv.ParseInt(cpu[1], 10, 64)
		if e1 != nil || e2 != nil || period <= 0 || quota*1000/period != int64(limits.CPUs*1000) || strings.TrimSpace(lines[1]) != fmt.Sprint(int64(limits.MemoryMB)<<20) || strings.TrimSpace(lines[2]) != fmt.Sprint(limits.PIDs) {
			t.Fatal("effective cgroup limits differ from reservation", cgroups)
		}
		uid := strings.Fields(lines[3])
		if len(uid) != 3 || uid[0] != "0" || uid[1] == "0" {
			t.Fatal("workload UID namespace not remapped", cgroups)
		}
		effective = append(effective, map[string]any{"allocation": a.Allocation, "host_config": got.HostConfig, "networks": got.NetworkSettings.Networks, "cgroup_and_uid_map": cgroups})
		if n > 0 {
			if err := client.Started(ctx, assignments[0]); err == nil {
				t.Fatal("retired allocation command accepted")
			}
		}
		wait("linked serving echo", func() bool {
			var replica string
			var generation, epoch int64
			err := conn.QueryRow(ctx, "SELECT r.replica_id,r.generation,r.agent_epoch FROM "+schema+".app_replicas r WHERE r.agent_id=$1 AND r.state='ready'", allocation.ID).Scan(&replica, &generation, &epoch)
			if errors.Is(err, pgx.ErrNoRows) {
				return false
			}
			if err != nil {
				t.Fatal(err)
			}
			request, _ := http.NewRequestWithContext(ctx, "POST", "https://worker.invalid/echo", strings.NewReader("useful-echo-"+allocation.ID))
			request.Header.Set(ingress.ReplicaHeader, replica)
			request.Header.Set(ingress.GenerationHeader, fmt.Sprint(generation))
			response, e := gateway.Transport(ingress.WorkerIdentity(allocation.ID, epoch)).RoundTrip(request)
			if e != nil {
				return false
			}
			defer response.Body.Close()
			body, _ := io.ReadAll(io.LimitReader(response.Body, 256))
			if response.StatusCode != 200 {
				return false
			}
			if string(body) != "useful-echo-"+allocation.ID {
				t.Fatal("echo payload mismatch")
			}
			if response.Header.Get("X-Echo-Warmed") != "True" {
				t.Fatal("allocation served before app warmup")
			}
			instance := response.Header.Get("X-Echo-Instance")
			if instance == "" {
				t.Fatal("missing process identity")
			}
			if instances[instance] {
				t.Fatal("model process was reused")
			}
			instances[instance] = true
			return true
		})
		if err = provider.Terminate(ctx, allocation.Ref); err != nil {
			t.Fatal(err)
		}
		wait("confirmed release", func() bool {
			_, held, e := store.ReadHostAssignments(ctx, alloc.Member(), hostSpec.ID)
			if e != nil {
				t.Fatal(e)
			}
			return len(held) == 0
		})
		if _, err = os.Stat(filepath.Join(dir, a.Allocation)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("artifact root retained", err)
		}
		if out := strings.TrimSpace(string(docker("ps", "-aq", "--filter", "label=semaphore.agent="+allocation.ID))); out != "" {
			t.Fatal("containers retained", out)
		}
		if out := strings.TrimSpace(string(docker("network", "ls", "-q", "--filter", "label=semaphore.agent="+allocation.ID))); out != "" {
			t.Fatal("network retained", out)
		}
		if out := strings.TrimSpace(string(docker("volume", "ls", "-q", "--filter", "label=semaphore.agent="+allocation.ID))); out != "" {
			t.Fatal("volume retained", out)
		}
		// The allocator owns final ledger reconciliation after host-authenticated cleanup.
		if _, err = alloc.Reconcile(ctx); err != nil {
			t.Fatal(err)
		}
	}
	current := client.Credential()
	if current.Member.ID != original.Member.ID || current.Member.Epoch != original.Member.Epoch || current.HostEpoch != original.HostEpoch || verifier.calls.Load() != verificationCalls {
		t.Fatal("warm reuse changed/enrolled host authority")
	}
	if assignments[0].Allocation == assignments[1].Allocation || assignments[0].ContainerName == assignments[1].ContainerName {
		t.Fatal("allocation identity reused")
	}
	report := map[string]any{"scope": "local Linux CPU; fixture host identity; no provider or GPU qualification", "daemon": ref, "host": hostSpec.ID, "host_epoch": original.HostEpoch, "host_agent_epoch": original.Member.Epoch, "allocations": assignments, "fresh_processes": len(instances), "effective_containers": effective, "host_reenrollments": 0, "cleanup_confirmed": true, "app_warmup_per_fresh_process": true}
	evidence, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if out := os.Getenv("SEMA_HARNESS_OUT"); out != "" {
		if err = os.WriteFile(filepath.Join(out, "warm-host-rehearsal.json"), append(evidence, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Log(string(evidence))
}

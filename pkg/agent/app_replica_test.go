package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/semaphoreinf/platform/pkg/appartifact"
	"github.com/semaphoreinf/platform/pkg/appsecret"
	"github.com/semaphoreinf/platform/pkg/appspec"
)

func echoSpec(t *testing.T) appspec.Spec {
	t.Helper()
	spec, err := appspec.Load("../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	source, err := os.ReadFile("../../apps/echo/server.py")
	if err != nil || string(source) != spec.Command[3] {
		t.Fatalf("echo source/spec drift: %v", err)
	}
	return spec
}

func freePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	return port
}

func echoInstance(t *testing.T, endpoint string) string {
	t.Helper()
	client := http.Client{Timeout: time.Second}
	response, err := client.Get(strings.TrimSuffix(endpoint, "/echo") + "/instance")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	data, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != 200 {
		t.Fatalf("instance: %s %v", data, err)
	}
	return string(data)
}

func assertEcho(t *testing.T, endpoint string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(endpoint, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.CloseNow() }()
	for _, kind := range []websocket.MessageType{websocket.MessageText, websocket.MessageBinary} {
		payload := []byte("opaque echo bytes")
		if kind == websocket.MessageBinary {
			payload = []byte{0, 255, 1, 2, 0, 129}
		}
		if err := conn.Write(ctx, kind, payload); err != nil {
			t.Fatal(err)
		}
		gotKind, got, err := conn.Read(ctx)
		if err != nil || gotKind != kind || !bytes.Equal(got, payload) {
			t.Fatalf("echo: %v %v %v", gotKind, got, err)
		}
	}
	_ = conn.Close(websocket.StatusNormalClosure, "done")
}

func exerciseReplica(t *testing.T, dev bool, recycle string) {
	t.Helper()
	spec := echoSpec(t)
	port := freePort(t)
	spec.Recycle = recycle
	if dev {
		python, err := exec.LookPath("python3")
		if err != nil {
			t.Fatal(err)
		}
		spec.Command[0] = python
		spec.Port = port
		spec.Env = []string{"PORT=" + strconv.Itoa(port)}
	}
	replica, err := NewAppReplica(spec, AppReplicaOptions{HostPort: port, DevCommand: dev})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		if err := replica.Close(ctx); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	if err := replica.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if !replica.Ready() {
		t.Fatal("started replica not ready")
	}
	first := echoInstance(t, replica.Endpoint())
	assertEcho(t, replica.Endpoint())
	if err := replica.Start(ctx); err == nil {
		t.Fatal("duplicate start accepted")
	}
	if err := replica.Recycle(ctx); err != nil {
		t.Fatal(err)
	}
	second := echoInstance(t, replica.Endpoint())
	assertEcho(t, replica.Endpoint())
	if (first != second) != (recycle == "restart_after_session") {
		t.Fatalf("recycle policy %s: %s -> %s", recycle, first, second)
	}
	if recycle == "reuse" {
		if err := replica.Restart(ctx); err != nil {
			t.Fatal(err)
		}
		if third := echoInstance(t, replica.Endpoint()); third == second {
			t.Fatalf("forced restart kept instance %s", third)
		}
		assertEcho(t, replica.Endpoint())
	}
	if err := replica.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if replica.Ready() {
		t.Fatal("closed replica ready")
	}
	client := http.Client{Timeout: time.Second}
	if resp, err := client.Get(replica.Endpoint()); err == nil {
		_ = resp.Body.Close()
		t.Fatal("echo still serving after close")
	}
	if err := replica.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := replica.Start(ctx); err == nil {
		t.Fatal("closed replica restarted")
	}
	if err := replica.Recycle(ctx); err == nil {
		t.Fatal("closed replica recycled")
	}
	if !dev {
		out, err := exec.Command("docker", "ps", "--all", "--filter", "label=semaphore.replica="+replica.name, "--format", "{{.ID}}").CombinedOutput()
		if err != nil || strings.TrimSpace(string(out)) != "" {
			t.Fatalf("owned container leaked: %s %v", out, err)
		}
	}
}

func TestAppReplicaCPUCommandLifecycle(t *testing.T) {
	for _, policy := range []string{"restart_after_session", "reuse"} {
		t.Run(policy, func(t *testing.T) { exerciseReplica(t, true, policy) })
	}
}

func TestAppReplicaDockerLifecycle(t *testing.T) {
	if os.Getenv("SEMA_TEST_DOCKER") != "1" {
		t.Skip("set SEMA_TEST_DOCKER=1 for actual CPU container lifecycle")
	}
	exerciseReplica(t, false, "restart_after_session")
}

func TestAppReplicaDockerExactImage(t *testing.T) {
	proofPath := os.Getenv("SEMA_TEST_EXACT_IMAGE_PROOF")
	if proofPath == "" {
		t.Skip("set SEMA_TEST_EXACT_IMAGE_PROOF to the exact echo image documents")
	}
	raw, err := os.ReadFile(proofPath)
	if err != nil {
		t.Fatal(err)
	}
	var proof appspec.ImageProof
	if err := json.Unmarshal(raw, &proof); err != nil {
		t.Fatal(err)
	}
	spec := echoSpec(t)
	resolved, err := proof.Resolve(spec.Image)
	if err != nil {
		t.Fatal(err)
	}
	port := freePort(t)
	replica, err := NewAppReplica(spec, AppReplicaOptions{
		HostPort: port, ResolvedImage: &resolved,
		Labels: map[string]string{"semaphore.verification": "core02a-image-20261112"},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := replica.Close(ctx); err != nil {
			t.Errorf("close exact image fixture: %v", err)
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	if err := replica.Start(ctx); err != nil || !replica.Ready() {
		t.Fatalf("exact image failed to become ready: %v", err)
	}
	endpoint := "ws" + strings.TrimPrefix(replica.Endpoint(), "http")
	ws, _, err := websocket.Dial(ctx, endpoint, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ws.CloseNow() }()
	if err := ws.Write(ctx, websocket.MessageText, []byte("exact-image")); err != nil {
		t.Fatal(err)
	}
	if _, data, err := ws.Read(ctx); err != nil || string(data) != "exact-image" {
		t.Fatalf("exact-image echo: %q %v", data, err)
	}
}

func TestAppReplicaRefusesExactImageMismatchBeforeStart(t *testing.T) {
	spec := echoSpec(t)
	image := appspec.ResolvedImage{
		Reference: "python@sha256:" + strings.Repeat("b", 64), ConfigDigest: "sha256:" + strings.Repeat("c", 64),
		Platform: appspec.ExactImagePlatform,
	}
	docker := t.TempDir() + "/docker"
	script := `#!/bin/sh
case "$1" in
    create)
        case " $* " in
			*" --platform linux/amd64 "*" ` + image.Reference + ` "*) ;;
            *) exit 1 ;;
        esac
        echo 'pulling child layers' >&2
        printf '%064d\n' 1
        ;;
    inspect) printf '[{"Image":"sha256:%064d"}]\n' 2 ;;
    *) exit 1 ;;
esac
`
	if err := os.WriteFile(docker, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	replica, err := NewAppReplica(spec, AppReplicaOptions{HostPort: freePort(t), Docker: docker, ResolvedImage: &image})
	if err != nil {
		t.Fatal(err)
	}
	if err := replica.Start(t.Context()); err == nil || !strings.Contains(err.Error(), "differs from the verified manifest and config digests") {
		t.Fatalf("image mismatch was not refused: %v", err)
	}
	if replica.Ready() || replica.supervisor.Running() || replica.container != strings.Repeat("0", 63)+"1" {
		t.Fatal("mismatched image started or its cleanup identity was lost")
	}
}

func TestAppReplicaRefusesUnsafeAllocations(t *testing.T) {
	spec := echoSpec(t)
	for _, opts := range []AppReplicaOptions{{HostPort: 0}, {HostPort: 8765, GPUs: []string{"0"}}, {HostPort: 1234, DevCommand: true}, {HostPort: 8765, BaselineToleranceMiB: -1}} {
		if _, err := NewAppReplica(spec, opts); err == nil {
			t.Fatalf("accepted %+v", opts)
		}
	}
	spec.GPU = appspec.GPU{Type: "customer-device", Count: 2}
	for _, opts := range []AppReplicaOptions{{HostPort: 8765, GPUs: []string{"0", "0"}}, {HostPort: 8765, GPUs: []string{"0", "1"}, DevCommand: true}, {HostPort: 8765, GPUs: []string{"0", "1,2"}}} {
		if _, err := NewAppReplica(spec, opts); err == nil {
			t.Fatalf("accepted %+v", opts)
		}
	}
}

func TestRuntimeStopRefusalHoldsReplica(t *testing.T) {
	spec := echoSpec(t)
	port := freePort(t)
	spec.Port = port
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	spec.Command[0] = python
	spec.Env = []string{"PORT=" + strconv.Itoa(port)}
	replica, err := NewAppReplica(spec, AppReplicaOptions{HostPort: port, DevCommand: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		replica.supervisor.AfterStop = nil
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := replica.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	if err := replica.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	replica.supervisor.AfterStop = func(context.Context) error { return errors.New("unconfirmed external runtime") }
	if err := replica.Recycle(context.Background()); err == nil || !strings.Contains(err.Error(), "unconfirmed") {
		t.Fatalf("runtime stop refusal lost: %v", err)
	}
	if replica.Ready() {
		t.Fatal("capacity returned on uncertain stop")
	}
	if replica.supervisor.cmd != nil || !replica.supervisor.pendingStop {
		t.Fatal("uncertain runtime stop retained a stale process identity")
	}
	if err := replica.supervisor.Start(context.Background()); err == nil {
		t.Fatal("uncertain runtime allowed a new start")
	}
	if err := replica.Close(context.Background()); err == nil {
		t.Fatal("uncertain close reported success")
	}
}

// R7: GPU revisions take the exact image path with artifacts and runtime secrets, like CPU
// revisions; the device binding still must match the spec exactly.
func TestAppReplicaAcceptsArtifactsAndSecretsForGPURevisions(t *testing.T) {
	spec := echoSpec(t)
	spec.GPU = appspec.GPU{Type: "L40S", Count: 1}
	spec.Artifacts = &appspec.ArtifactManifest{
		MountPath: "/semaphore/artifacts",
		Files:     []appspec.ArtifactFile{{Path: "weights.bin", Size: 40, SHA256: "sha256:" + strings.Repeat("d", 64)}},
	}
	image := appspec.ResolvedImage{
		Reference: "python@sha256:" + strings.Repeat("b", 64), ConfigDigest: "sha256:" + strings.Repeat("c", 64),
		Platform: appspec.ExactImagePlatform,
	}
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	store, err := appartifact.OpenLocal(root)
	if err != nil {
		t.Fatal(err)
	}
	sample := func(context.Context, []string) (map[string]int, error) { return map[string]int{}, nil }
	secrets := func(context.Context) ([]appsecret.RuntimeSecret, error) { return nil, nil }
	device := "GPU-12345678-1234-1234-1234-123456789abc"
	opts := AppReplicaOptions{
		HostPort: freePort(t), ResolvedImage: &image, GPUs: []string{device},
		Organization: "org_fixture", ArtifactStore: store, LoadSecrets: secrets, Sample: sample,
	}
	if _, err := NewAppReplica(spec, opts); err != nil {
		t.Fatalf("GPU revision with artifacts and secrets refused: %v", err)
	}
	missing := opts
	missing.GPUs = nil
	if _, err := NewAppReplica(spec, missing); err == nil {
		t.Fatal("a GPU spec without its exact devices was accepted")
	}
	cpu := opts
	cpu.GPUs = nil
	cpuSpec := spec
	cpuSpec.GPU = appspec.GPU{}
	cpuSpec.Artifacts = nil
	if _, err := NewAppReplica(cpuSpec, cpu); err != nil {
		t.Fatalf("CPU revision refused: %v", err)
	}
}

// TestAppReplicaRunsTheLocalDevelopmentImage: `sema-app run` starts the image it just built,
// not the spec's pinned placeholder, and the option cannot be mixed with exact verification.
func TestAppReplicaRunsTheLocalDevelopmentImage(t *testing.T) {
	// Load the spec directly: echoSpec also checks the known echo source/spec drift.
	spec, err := appspec.Load("../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(t.TempDir(), "create-args")
	docker := t.TempDir() + "/docker"
	script := `#!/bin/sh
case "$1" in
    create) echo "$*" > '` + record + `'; exit 1 ;;
    *) exit 0 ;;
esac
`
	if err := os.WriteFile(docker, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	replica, err := NewAppReplica(spec, AppReplicaOptions{HostPort: freePort(t), Docker: docker, LocalImage: "sema-local/echo:dev"})
	if err != nil {
		t.Fatal(err)
	}
	_ = replica.Start(t.Context())
	args, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(args), " sema-local/echo:dev ") || strings.Contains(string(args), spec.Image) {
		t.Fatalf("docker create args = %s", args)
	}
	exact := appspec.ResolvedImage{Reference: spec.Image, ConfigDigest: "sha256:" + strings.Repeat("c", 64), Platform: appspec.ExactImagePlatform}
	for _, opts := range []AppReplicaOptions{
		{HostPort: 8765, LocalImage: "sema-local/echo:dev", ResolvedImage: &exact},
		{HostPort: spec.Port, LocalImage: "sema-local/echo:dev", DevCommand: true},
		{HostPort: 8765, LocalImage: "--privileged"},
		{HostPort: 8765, LocalImage: "bad image"},
	} {
		if _, err := NewAppReplica(spec, opts); err == nil {
			t.Errorf("accepted %+v", opts)
		}
	}
}

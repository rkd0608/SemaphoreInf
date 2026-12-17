package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

const engineAppJSON = `{
  "engine": "%s",
  "name": "chat",
  "command": ["vllm", "serve", "Qwen/Qwen2.5-0.5B-Instruct"],
  "port": 8000,
  "path": "/v1/completions",
  "protocol": "http_stream",
  "health": {"path": "/health", "startup_timeout_s": 600},
  "gpu": {"type": "H100", "count": 1},
  "session": {"idle_timeout_s": 120, "max_duration_s": 300},
  "scaling": {"min_warm": 0, "max_replicas": 1}
}
`

func writeEngineProject(t *testing.T, engine string, extra map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{"app.json": strings.Replace(engineAppJSON, "%s", engine, 1)}
	for name, data := range extra {
		files[name] = data
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestLoadAppSpecResolvesTheEngine(t *testing.T) {
	dir := writeEngineProject(t, "vllm@0.35-cu13", nil)
	spec, err := loadAppSpec(filepath.Join(dir, "app.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(spec.Image, "docker.io/vllm/vllm-openai@sha256:626d4b15") {
		t.Fatalf("image %q", spec.Image)
	}
	pending := writeEngineProject(t, "vllm@0.32-cu129", nil)
	if _, err := loadAppSpec(filepath.Join(pending, "app.json")); err == nil || !strings.Contains(err.Error(), "not published") {
		t.Fatalf("pending engine: %v", err)
	}
}

// Deploy sends the engine's image and its verified proof; the project file keeps the engine.
func TestDeploySendsTheEngineImageAndProof(t *testing.T) {
	dir := writeEngineProject(t, "vllm@0.35-cu13", map[string]string{"image-proof.json": `{"stale":true}`})
	plan, err := loadDeployPlan(dir, deployOptions{org: "org_a", timeout: time.Second, poll: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	steps := &fakeDeploySteps{statuses: []deployedStatus{readyStatus()}}
	var out bytes.Buffer
	if _, err := runDeployFlow(context.Background(), plan, steps, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Join(steps.calls, ",") != "put" || !strings.Contains(out.String(), "vllm@0.35-cu13") {
		t.Fatalf("steps %v\n%s", steps.calls, out.String())
	}
	sent, err := appspec.Parse(steps.putSpec)
	if err != nil {
		t.Fatal(err)
	}
	var proof appspec.ImageProof
	if err := json.Unmarshal(steps.putProof, &proof); err != nil {
		t.Fatal(err)
	}
	if _, err := proof.Resolve(sent.Image); err != nil {
		t.Fatalf("proof does not verify the sent image: %v", err)
	}
	kept, _ := os.ReadFile(filepath.Join(dir, "app.json"))
	if !strings.Contains(string(kept), `"engine": "vllm@0.35-cu13"`) || strings.Contains(string(kept), "sha256") {
		t.Fatalf("app.json rewritten:\n%s", kept)
	}
	// A Dockerfile beside an engine is ambiguous unless --no-build says to deploy the engine.
	built := writeEngineProject(t, "vllm@0.35-cu13", map[string]string{"Dockerfile": "FROM scratch\n"})
	if _, err := loadDeployPlan(built, deployOptions{org: "org_a", timeout: time.Second}); err == nil || !strings.Contains(err.Error(), "--no-build") {
		t.Fatalf("engine and Dockerfile: %v", err)
	}
	if _, err := loadDeployPlan(built, deployOptions{org: "org_a", noBuild: true, timeout: time.Second}); err != nil {
		t.Fatal(err)
	}
}

type cudaFactSteps struct {
	fakeDeploySteps
	fleet []appdir.PlacementCUDA
}

func (s *cudaFactSteps) placementCUDA(context.Context, string) ([]appdir.PlacementCUDA, error) {
	return s.fleet, nil
}

// Tonight's failure, caught on the developer's machine: a CUDA 13 engine on CUDA 12.9 workers
// warns before upload and names the engine that runs there.
func TestDeployWarnsBeforeUploadWhenTheImageIsTooNewForTheFleet(t *testing.T) {
	r575 := []appdir.PlacementCUDA{{Name: "nebius-h100", Provider: "nebius", GPU: appspec.GPU{Type: "H100", Count: 1},
		DriverMax: appspec.CUDAVersion{Major: 12, Minor: 9}}}
	for engine, warns := range map[string]bool{"vllm@0.35-cu13": true, "vllm@0.10-cu128": false} {
		plan, err := loadDeployPlan(writeEngineProject(t, engine, nil), deployOptions{org: "org_a", timeout: time.Second, poll: time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		steps := &cudaFactSteps{fakeDeploySteps: fakeDeploySteps{statuses: []deployedStatus{readyStatus()}}, fleet: r575}
		var out bytes.Buffer
		if _, err := runDeployFlow(context.Background(), plan, steps, &out); err != nil {
			t.Fatal(err)
		}
		got := strings.Contains(out.String(), "Warning:") && strings.Contains(out.String(), `"engine": "vllm@0.10-cu128"`)
		if got != warns {
			t.Fatalf("%s: warned=%v\n%s", engine, got, out.String())
		}
	}
	// On R595 workers the CUDA 13 engine fits.
	r595 := []appdir.PlacementCUDA{{Name: "nebius-h100", Provider: "nebius", GPU: appspec.GPU{Type: "H100", Count: 1},
		DriverMax: appspec.CUDAVersion{Major: 13, Minor: 2}}}
	resolved, err := resolveSpecEngine([]byte(strings.Replace(engineAppJSON, "%s", "vllm@0.35-cu13", 1)))
	if err != nil {
		t.Fatal(err)
	}
	if w := imageCUDAWarning(resolved.Spec, resolved.Proof, r595); w != "" {
		t.Fatalf("R595 fleet warned: %s", w)
	}
	if w := imageCUDAWarning(resolved.Spec, resolved.Proof, nil); w != "" {
		t.Fatalf("no facts warned: %s", w)
	}
}

func TestParsePlacementCUDA(t *testing.T) {
	facts, err := parsePlacementCUDA([]byte(`{"data":{"model_apis":false,"gpu_placements":[{"name":"n","provider":"nebius","gpu_type":"H100","gpu_count":1,"driver_max":"12.9"}]}}`))
	if err != nil || len(facts) != 1 || facts[0].DriverMax != (appspec.CUDAVersion{Major: 12, Minor: 9}) {
		t.Fatalf("%+v %v", facts, err)
	}
	if facts, err := parsePlacementCUDA([]byte(`{"data":{"model_apis":true}}`)); err != nil || len(facts) != 0 {
		t.Fatalf("older server: %+v %v", facts, err)
	}
	if _, err := parsePlacementCUDA([]byte(`{"data":{"gpu_placements":[{"name":"n","driver_max":"twelve"}]}}`)); err == nil {
		t.Fatal("bad driver accepted")
	}
}

// Pinning weights re-writes app.json; the rewrite keeps naming the engine, not its digest.
func TestPinningWeightsKeepsTheEngine(t *testing.T) {
	spec := strings.Replace(engineAppJSON, "%s", "vllm@0.10-cu128", 1)
	spec = strings.Replace(spec, `  "scaling"`, `  "artifacts": {"mount_path": "`+appspec.ArtifactMountRoot+`/model", "files": []},
  "sessions_per_replica": 1,
  "recycle": "reuse",
  "scaling"`, 1)
	dir := writeEngineProject(t, "unused", nil)
	if err := os.WriteFile(filepath.Join(dir, "app.json"), []byte(spec), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "weights"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "weights", "config.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	plan, err := loadDeployPlan(dir, deployOptions{org: "org_a", timeout: time.Second, poll: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	steps := &fakeDeploySteps{artifactID: "art_1", statuses: []deployedStatus{readyStatus()}}
	if _, err := runDeployFlow(context.Background(), plan, steps, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	kept, _ := os.ReadFile(filepath.Join(dir, "app.json"))
	if !strings.Contains(string(kept), `"engine": "vllm@0.10-cu128"`) || strings.Contains(string(kept), `"image"`) ||
		!strings.Contains(string(kept), `"config.json"`) {
		t.Fatalf("pinned app.json:\n%s", kept)
	}
	if sent, err := appspec.Parse(steps.putSpec); err != nil || !strings.Contains(sent.Image, "df2607b2") || len(sent.Artifacts.Files) != 1 {
		t.Fatalf("sent %+v %v", sent, err)
	}
}

// Tonight's second failure: the raw v0.32.0-cu129 digest declares CUDA 12.9 and passes the CUDA
// preflight, but its torchcodec kills vLLM at start. Deploy warns and names the engine.
func TestDeployWarnsAboutAKnownBrokenUpstreamImage(t *testing.T) {
	raw := strings.Replace(engineAppJSON, `"engine": "%s"`, `"image": "docker.io/vllm/vllm-openai@sha256:bc0445dac61accbf1c3b17fbb524a71eee0b1b32f55ba45952095e3be8991c3f"`, 1)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "app.json"), []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	plan, err := loadDeployPlan(dir, deployOptions{org: "org_a", noBuild: true, timeout: time.Second, poll: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if _, err := runDeployFlow(context.Background(), plan, &fakeDeploySteps{statuses: []deployedStatus{readyStatus()}}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "remove-torchcodec") || !strings.Contains(out.String(), `"vllm@0.10-cu128"`) {
		t.Fatalf("no known-broken warning:\n%s", out.String())
	}
}

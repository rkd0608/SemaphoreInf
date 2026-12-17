package engines

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

const engineSpec = `{
  "engine": "vllm@0.35-cu13",
  "name": "chat",
  "protocol": "http_stream",
  "port": 8000,
  "path": "/v1/completions",
  "command": ["vllm", "serve", "Qwen/Qwen2.5-0.5B-Instruct"],
  "health": {"path": "/health", "startup_timeout_s": 600},
  "gpu": {"type": "H100", "count": 1},
  "session": {"idle_timeout_s": 120, "max_duration_s": 300},
  "scaling": {"min_warm": 0, "max_replicas": 1}
}`

func TestResolveSpecReplacesEngineWithItsPinnedImage(t *testing.T) {
	c := catalog(t)
	out, err := c.ResolveSpec([]byte(engineSpec))
	if err != nil {
		t.Fatal(err)
	}
	if out.Engine == nil || strings.Contains(string(out.Spec), `"engine"`) {
		t.Fatalf("%s", out.Spec)
	}
	var fields map[string]any
	if err := json.Unmarshal(out.Spec, &fields); err != nil || fields["image"] != out.Engine.Image || fields["name"] != "chat" {
		t.Fatalf("%v %s", err, out.Spec)
	}
	if _, err := appspec.Parse(out.Spec); err != nil {
		t.Fatalf("resolved spec does not parse: %v\n%s", err, out.Spec)
	}
	var proof appspec.ImageProof
	if err := json.Unmarshal(out.Proof, &proof); err != nil {
		t.Fatal(err)
	}
	if _, err := proof.Resolve(out.Engine.Image); err != nil {
		t.Fatal(err)
	}
	// The same image is allowed alongside the engine (a pinned file); another is refused.
	same := strings.Replace(engineSpec, `"name"`, `"image": "`+out.Engine.Image+`",
  "name"`, 1)
	if _, err := c.ResolveSpec([]byte(same)); err != nil {
		t.Fatal(err)
	}
	other := strings.Replace(engineSpec, `"name"`, `"image": "docker.io/library/x@sha256:`+strings.Repeat("a", 64)+`",
  "name"`, 1)
	if _, err := c.ResolveSpec([]byte(other)); err == nil || !strings.Contains(err.Error(), "remove image") {
		t.Fatalf("conflicting image: %v", err)
	}
}

func TestResolveSpecLeavesPlainSpecsAndRefusesBadEngines(t *testing.T) {
	c := catalog(t)
	plain := []byte(`{"name":"x","image":"y"}`)
	out, err := c.ResolveSpec(plain)
	if err != nil || string(out.Spec) != string(plain) || out.Engine != nil || out.Proof != nil {
		t.Fatalf("%v %+v", err, out)
	}
	// An engine runs only on the GPU types it was tested on.
	if _, err := c.ResolveSpec([]byte(strings.Replace(engineSpec, `"H100"`, `"A10G"`, 1))); err == nil || !strings.Contains(err.Error(), "tested on H100") {
		t.Fatalf("untested GPU: %v", err)
	}
	for _, bad := range []string{`{"engine": 3}`, `{"engine": ""}`, `{"engine": "vllm@latest"}`, `{"engine": "vllm@0.32-cu129"}`} {
		if _, err := c.ResolveSpec([]byte(bad)); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}

func TestWithEngineRestoresTheField(t *testing.T) {
	for _, spec := range []string{"{\n  \"name\": \"x\"\n}\n", "{}"} {
		out, err := WithEngine([]byte(spec), "vllm@0.35-cu13")
		if err != nil {
			t.Fatal(err)
		}
		ref, err := SpecEngine(out)
		if err != nil || ref != "vllm@0.35-cu13" || !json.Valid(out) {
			t.Fatalf("%q %v %s", ref, err, out)
		}
	}
	if same, _ := WithEngine([]byte("{}"), ""); string(same) != "{}" {
		t.Fatal("no engine changed the spec")
	}
}

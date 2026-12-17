package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/loadtest"
)

func TestInitWebSocketStarter(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "new-project")
	args := []string{"--dir", dir, "starter-test"}
	if err := runAppInit(args, io.Discard); err != nil {
		t.Fatal(err)
	}
	read := func(name string) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	spec, err := appspec.Parse(read("app.json"))
	if err != nil || spec.Name != "starter-test" || spec.Protocol != "websocket" || spec.GPU.Count != 0 ||
		strings.Join(spec.Command, " ") != "python -u /app/server.py" || len(read("server.py")) == 0 {
		t.Fatalf("starter app spec runs %v: %v", spec.Command, err)
	}
	if !bytes.Contains(read("Dockerfile"), []byte("COPY server.py /app/server.py")) {
		t.Fatal("the Dockerfile does not ship server.py where app.json runs it")
	}
	var proof appspec.ImageProof
	if err := json.Unmarshal(read("image-proof.json"), &proof); err != nil {
		t.Fatal(err)
	}
	if image, err := proof.Resolve(spec.Image); err != nil || image.Reference != spec.Image {
		t.Fatalf("starter image proof: %v", err)
	}
	if !bytes.HasPrefix(read("Dockerfile"), []byte("FROM "+spec.Image+"\n")) {
		t.Fatal("Dockerfile image differed from the app spec")
	}
	if string(read(".dockerignore")) != "*\n!server.py\n" {
		t.Fatal("starter did not limit the Docker build context to app source")
	}
	if _, err := loadtest.LoadWebSocketFixture(filepath.Join(dir, "fixture.json")); err != nil {
		t.Fatal(err)
	}
	clientPath := filepath.Join(dir, "client.sh")
	clientInfo, err := os.Stat(clientPath)
	if err != nil || clientInfo.Mode().Perm()&0o111 == 0 {
		t.Fatalf("starter client is not executable: %v", err)
	}
	if err := os.WriteFile(clientPath, []byte("keep this local edit"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := runAppInit(args, io.Discard); err == nil || string(read("client.sh")) != "keep this local edit" {
		t.Fatal("init overwrote an existing project")
	}
}

func TestAppTestCredentialRouting(t *testing.T) {
	local := strings.Repeat("a", 32)
	grant := "sg_" + strings.Repeat("b", 64)
	for _, tc := range []struct{ url, want string }{
		{"ws://127.0.0.1:8080/v1/apps/test/sessions", local},
		{"wss://apps.example.test/v1/apps/test/sessions?format=raw", grant},
		{"ws://apps.example.test/v1/apps/test/sessions", ""},
		{"wss://apps.example.test/v1/apps/test/sessions?session_grant=redacted", ""},
		{"wss://apps.example.test/v1/apps/test/sessions?mode=" + grant, ""},
	} {
		got, err := appTestCredential(tc.url, local, grant)
		if got != tc.want || (err != nil) != (tc.want == "") {
			t.Fatalf("credential route outcome differed: %v", err)
		}
	}
}

func TestInitStarterTemplatesAndGPU(t *testing.T) {
	gpuDir := filepath.Join(t.TempDir(), "gpu-echo")
	var out bytes.Buffer
	if err := runAppInit([]string{"--dir", gpuDir, "--gpu", "L40S", "gpu-echo"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "sema-app run") || !strings.Contains(out.String(), "sema-app deploy") {
		t.Fatalf("init did not say what to do next:\n%s", out.String())
	}
	spec, err := appspec.Load(filepath.Join(gpuDir, "app.json"))
	if err != nil || spec.GPU != (appspec.GPU{Type: "L40S", Count: 1}) {
		t.Fatalf("--gpu spec = %+v %v", spec.GPU, err)
	}

	llmDir := filepath.Join(t.TempDir(), "my-llm")
	out.Reset()
	if err := runAppInit([]string{"--dir", llmDir, "--template", "llm", "my-llm"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "./fetch-weights.sh") {
		t.Fatalf("llm init next steps:\n%s", out.String())
	}
	raw, err := os.ReadFile(filepath.Join(llmDir, "app.json"))
	if err != nil {
		t.Fatal(err)
	}
	// The starter names the Semafore-tested engine; the CLI resolves it to the pinned image.
	if !strings.Contains(string(raw), `"engine": "vllm@0.10-cu128"`) || strings.Contains(string(raw), `"image"`) {
		t.Fatalf("llm app.json does not name the engine:\n%s", raw)
	}
	resolved, err := resolveSpecEngine(raw)
	if err != nil {
		t.Fatal(err)
	}
	var llm appspec.Spec
	if err := json.Unmarshal(resolved.Spec, &llm); err != nil {
		t.Fatal(err)
	}
	if llm.Protocol != "http_stream" || llm.GPU != (appspec.GPU{Type: "L40S", Count: 1}) || llm.Artifacts == nil ||
		llm.Artifacts.MountPath != appspec.ArtifactMountRoot+"/model" || len(llm.Artifacts.Files) != 0 ||
		!strings.Contains(strings.Join(llm.Command, " "), "--served-model-name my-llm") {
		t.Fatalf("llm spec = %+v", llm)
	}
	// With the manifest pinned from real files, the starter spec is a valid deployable spec.
	llm.Artifacts.Files = []appspec.ArtifactFile{{Path: "config.json", Size: 2, SHA256: "sha256:" + strings.Repeat("a", 64)}}
	pinned, _ := json.Marshal(llm)
	if _, err := appspec.Parse(pinned); err != nil {
		t.Fatalf("pinned llm spec is invalid: %v", err)
	}
	request, err := os.ReadFile(filepath.Join(llmDir, "request.sh"))
	if err != nil || !strings.Contains(string(request), `"model":"my-llm"`) || !strings.Contains(string(request), "sema-app connect") {
		t.Fatalf("request.sh = %s (%v)", request, err)
	}
	for _, name := range []string{"fetch-weights.sh", "request.sh"} {
		if info, err := os.Stat(filepath.Join(llmDir, name)); err != nil || info.Mode().Perm()&0o111 == 0 {
			t.Fatalf("%s is missing or not executable: %v", name, err)
		}
	}

	for _, args := range [][]string{{"--template", "nope", "x"}, {"Bad_Name"}, {}} {
		if err := runAppInit(append([]string{"--dir", filepath.Join(t.TempDir(), "x")}, args...), io.Discard); err == nil {
			t.Errorf("init %v was accepted", args)
		}
	}
}

// Package appstarter packages the CLI's app templates with the binary.
package appstarter

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/engines"
)

//go:embed examples/echo.json echo/server.py starters/websocket/* starters/llm/*
var templates embed.FS

type File struct {
	Name       string
	Data       []byte
	Executable bool
}

// Options adjust a starter. GPUType places the app on that GPU (one per replica).
type Options struct {
	GPUType string
}

func (o Options) apply(spec *appspec.Spec) {
	if o.GPUType != "" {
		spec.GPU = appspec.GPU{Type: o.GPUType, Count: 1}
	}
}

// WebSocket is the echo starter on CPU, kept for existing callers.
func WebSocket(name string) ([]File, error) { return Echo(name, Options{}) }

// Echo is a WebSocket echo app. app.json runs /app/server.py from the image the Dockerfile
// builds, so editing server.py changes what `sema-app run` and `sema-app deploy` ship. The
// pinned base image in app.json is a placeholder that deploy replaces with the built digest.
func Echo(name string, opts Options) ([]File, error) {
	const template = "starters/websocket/"
	example, err := templates.ReadFile("examples/echo.json")
	if err != nil {
		return nil, err
	}
	spec, err := appspec.Parse(example)
	if err != nil {
		return nil, err
	}
	server, err := templates.ReadFile("echo/server.py")
	if err != nil {
		return nil, err
	}
	proofFile, err := templates.ReadFile(template + "image-proof.json")
	if err != nil {
		return nil, err
	}
	var proof appspec.ImageProof
	if err := json.Unmarshal(proofFile, &proof); err != nil {
		return nil, err
	}
	repository, _, _ := strings.Cut(spec.Image, "@")
	base := fmt.Sprintf("%s@sha256:%x", repository, sha256.Sum256(proof.Root))
	spec.Name = name
	spec.Image = base
	spec.Command = []string{"python", "-u", "/app/server.py"}
	spec.Scaling.MaxReplicas = 1
	opts.apply(&spec)
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	if _, err := proof.Resolve(spec.Image); err != nil {
		return nil, err
	}
	data, err := json.MarshalIndent(spec, "", "  ")
	if err != nil {
		return nil, err
	}
	files := []File{
		{Name: "app.json", Data: append(data, '\n')},
		{Name: "server.py", Data: server},
		{Name: "image-proof.json", Data: proofFile},
	}
	for _, name := range []string{".dockerignore", "Dockerfile", "README.md", "client.sh", "fixture.json"} {
		data, err := templates.ReadFile(template + name)
		if err != nil {
			return nil, err
		}
		if name == "Dockerfile" {
			data = []byte(strings.ReplaceAll(string(data), "{{IMAGE}}", base))
		}
		files = append(files, File{Name: name, Data: data, Executable: name == "client.sh"})
	}
	return files, nil
}

// LLM names a Semafore-tested vLLM engine (ADR-147) and serves ./weights with the
// OpenAI-compatible API over HTTP streaming. The CLI resolves the engine to its pinned image
// and verified image proof at validate and deploy time. The weights manifest starts empty;
// deploy fills it from ./weights.
const (
	// LLMEngine is the catalog engine new LLM projects use: the one proven on the fleet.
	LLMEngine    = "vllm@0.10-cu128"
	llmModelPath = appspec.ArtifactMountRoot + "/model"
	llmPort      = 8000
	defaultGPU   = "L40S"
)

func LLM(name string, opts Options) ([]File, error) {
	if opts.GPUType == "" {
		opts.GPUType = defaultGPU
	}
	catalog, err := engines.Load()
	if err != nil {
		return nil, err
	}
	engine, err := catalog.Resolve(LLMEngine)
	if err != nil {
		return nil, err
	}
	spec := appspec.Spec{
		Name:  name,
		Image: engine.Image,
		Command: []string{
			"python3", "-m", "vllm.entrypoints.openai.api_server",
			"--model", llmModelPath, "--served-model-name", name,
			"--host", "0.0.0.0", "--port", fmt.Sprint(llmPort),
			"--enforce-eager", "--gpu-memory-utilization", "0.30", "--disable-log-requests",
		},
		Port: llmPort, Path: "/v1/completions", Protocol: "http_stream",
		Health:             appspec.Health{Path: "/health", StartupTimeoutS: 600},
		SessionsPerReplica: 1,
		Session:            appspec.Session{IdleTimeoutS: 120, MaxDurationS: 300},
		Recycle:            "reuse",
		Scaling:            appspec.Scaling{MinWarm: 1, MaxReplicas: 1},
		Env:                []string{"HF_HUB_OFFLINE=1", "TRANSFORMERS_OFFLINE=1", "VLLM_NO_USAGE_STATS=1", "DO_NOT_TRACK=1", "HF_HOME=/tmp/hf"},
	}
	opts.apply(&spec)
	// Validate everything except the manifest, which deploy fills from ./weights.
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		return nil, err
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	fields["artifacts"] = map[string]any{"mount_path": llmModelPath, "files": []any{}}
	data, err := json.MarshalIndent(orderedSpec(fields), "", "  ")
	if err != nil {
		return nil, err
	}
	// The project names the engine, not its digest: the CLI resolves it on every validate and
	// deploy, so a fixed catalog entry reaches the project with the next CLI.
	data = bytes.Replace(data, []byte(`"image": "`+engine.Image+`",`), nil, 1)
	if data, err = engines.WithEngine(compactBlankLines(data), LLMEngine); err != nil {
		return nil, err
	}
	files := []File{{Name: "app.json", Data: append(data, '\n')}}
	for _, file := range []string{"README.md", "fetch-weights.sh", "request.sh"} {
		data, err := templates.ReadFile("starters/llm/" + file)
		if err != nil {
			return nil, err
		}
		data = []byte(strings.ReplaceAll(string(data), "{{APP}}", name))
		files = append(files, File{Name: file, Data: data, Executable: strings.HasSuffix(file, ".sh")})
	}
	return files, nil
}

// orderedSpec re-marshals through appspec.Spec field order with the empty manifest kept, so
// the starter's app.json reads in the usual order.
func orderedSpec(fields map[string]any) any {
	type spec struct {
		appspec.Spec
		Artifacts any `json:"artifacts"`
	}
	raw, _ := json.Marshal(fields)
	var out spec
	_ = json.Unmarshal(raw, &out.Spec)
	out.Artifacts = fields["artifacts"]
	return out
}

// compactBlankLines drops lines left empty by removing a field.
func compactBlankLines(data []byte) []byte {
	lines := bytes.Split(data, []byte("\n"))
	out := lines[:0]
	for _, line := range lines {
		if len(bytes.TrimSpace(line)) > 0 {
			out = append(out, line)
		}
	}
	return bytes.Join(out, []byte("\n"))
}

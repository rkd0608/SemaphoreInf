package appspec

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func valid() map[string]any {
	return map[string]any{
		"name":                 "my-voice-model",
		"image":                "registry.example/acme/voice@sha256:" + strings.Repeat("a", 64),
		"command":              []string{"python", "serve.py"},
		"port":                 8000,
		"path":                 "/v1/realtime",
		"protocol":             "websocket",
		"health":               map[string]any{"path": "/health", "startup_timeout_s": 900},
		"gpu":                  map[string]any{"type": "H100", "count": 1},
		"sessions_per_replica": 1,
		"session":              map[string]any{"idle_timeout_s": 120, "max_duration_s": 7200},
		"recycle":              "restart_after_session",
		"scaling":              map[string]any{"min_warm": 1, "max_replicas": 4},
	}
}

func encode(t *testing.T, spec map[string]any) []byte {
	t.Helper()
	data, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestValidSpecParses(t *testing.T) {
	spec, err := Parse(encode(t, valid()))
	if err != nil {
		t.Fatal(err)
	}
	if spec.Name != "my-voice-model" || spec.GPU.Count != 1 || spec.Capacity() != 1 || !spec.RestartAfterSession() {
		t.Fatalf("unexpected spec %+v", spec)
	}
}

func TestDigestBindsDefaultedMeaningAndCommand(t *testing.T) {
	input := valid()
	input["recycle"] = "reuse" // the default (ADR-089), so omitting it keeps the identity
	spec, err := Parse(encode(t, input))
	if err != nil {
		t.Fatal(err)
	}
	first, err := spec.Digest()
	if err != nil {
		t.Fatal(err)
	}
	delete(input, "recycle")
	delete(input, "sessions_per_replica")
	defaulted, err := Parse(encode(t, input))
	if err != nil {
		t.Fatal(err)
	}
	second, err := defaulted.Digest()
	if err != nil || first != second {
		t.Fatal("omitted defaults changed receipt identity")
	}
	defaulted.Command[0] = "different-executable"
	changed, err := defaulted.Digest()
	if err != nil || first == changed {
		t.Fatal("command change did not change receipt identity")
	}
}

func TestRefusalsNameTheField(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(map[string]any)
		reason string
	}{
		{"unpinned image", func(s map[string]any) { s["image"] = "acme/voice:latest" }, "image"},
		{"empty command", func(s map[string]any) { s["command"] = []string{} }, "command"},
		{"bad port", func(s map[string]any) { s["port"] = 70000 }, "port"},
		{"unknown protocol", func(s map[string]any) { s["protocol"] = "grpc" }, "protocol"},
		{"health path escape", func(s map[string]any) { s["health"] = map[string]any{"path": "../x", "startup_timeout_s": 900} }, "health"},
		{"too many gpus", func(s map[string]any) { s["gpu"] = map[string]any{"type": "H100", "count": 9} }, "gpu"},
		{"gpu type without count", func(s map[string]any) { s["gpu"] = map[string]any{"type": "H100", "count": 0} }, "gpu"},
		{"zero capacity", func(s map[string]any) { s["sessions_per_replica"] = 0 }, "sessions_per_replica"},
		{"short session cap", func(s map[string]any) { s["session"] = map[string]any{"idle_timeout_s": 120, "max_duration_s": 10} }, "session"},
		{"unknown recycle", func(s map[string]any) { s["recycle"] = "never" }, "recycle"},
		{"warm above max", func(s map[string]any) { s["scaling"] = map[string]any{"min_warm": 5, "max_replicas": 4} }, "scaling"},
		{"bad name", func(s map[string]any) { s["name"] = "My Model!" }, "name"},
		{"secret in env", func(s map[string]any) { s["env"] = []string{"HF_TOKEN=abc"} }, "env"},
		{"unknown field", func(s map[string]any) { s["engine"] = "vllm" }, "unknown"},
	}
	for _, c := range cases {
		spec := valid()
		c.mutate(spec)
		_, err := Parse(encode(t, spec))
		if err == nil || !strings.Contains(err.Error(), c.reason) {
			t.Fatalf("%s: want refusal naming %q, got %v", c.name, c.reason, err)
		}
	}
}

func TestOversizedSpecRefused(t *testing.T) {
	spec := valid()
	spec["command"] = []string{"python", strings.Repeat("x", 70*1024)}
	if _, err := Parse(encode(t, spec)); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("oversized spec accepted: %v", err)
	}
}

func TestCPUOnlyAppsAreAllowed(t *testing.T) {
	spec := valid()
	spec["gpu"] = map[string]any{"type": "", "count": 0}
	if _, err := Parse(encode(t, spec)); err != nil {
		t.Fatalf("CPU-only app refused: %v", err)
	}
}

func TestDefaultsAndOpaqueCommand(t *testing.T) {
	s := valid()
	delete(s, "path")
	delete(s, "recycle")
	delete(s, "sessions_per_replica")
	s["command"] = []string{"custom-runtime", "", "--anything=value"}
	s["env"] = []string{"LOG_LEVEL=debug", "EMPTY=", "VALUE=a=b"}
	spec, err := Parse(encode(t, s))
	// ADR-089: an omitted recycle policy keeps the process warm between sessions.
	if err != nil || spec.Path != "/" || spec.Capacity() != 1 || spec.RestartAfterSession() || spec.Recycle != "reuse" {
		t.Fatalf("defaults: %+v, %v", spec, err)
	}
}

func TestMalformedAndBoundaryRefusals(t *testing.T) {
	for _, data := range []string{"null", "[]", "{} {}", "{", `{"port":true}`} {
		if _, err := Parse([]byte(data)); err == nil {
			t.Fatalf("accepted malformed spec %q", data)
		}
	}
	cases := []struct {
		field string
		value any
	}{
		{"path", "//other/route"},
		{"path", "/%2e%2e/route"},
		{"path", "/x?q=y"},
		{"path", "/x#fragment"},
		{"path", "/x%00"},
		{"path", "/x%5cy"},
		{"health", map[string]any{"path": "/health", "startup_timeout_s": 3601}},
		{"gpu", map[string]any{"type": "", "count": 1}},
		{"gpu", map[string]any{"type": "H100", "count": -1}},
		{"scaling", map[string]any{"min_warm": -1, "max_replicas": 1}},
		{"scaling", map[string]any{"min_warm": 0, "max_replicas": 65}},
		{"session", map[string]any{"idle_timeout_s": 4, "max_duration_s": 60}},
		{"session", map[string]any{"idle_timeout_s": 120, "max_duration_s": 86401}},
		{"sessions_per_replica", 257},
		{"sessions_per_replica", nil},
		{"recycle", nil},
		{"command", []string{" "}},
		{"command", []string{"serve", "x\x00y"}},
		{"env", []string{"TOKEN=value"}},
		{"env", []string{"PRIVATE_KEY=value"}},
		{"env", []string{"LOG=info", "LOG=debug"}},
		{"env", []string{"INVALID"}},
		{"health", map[string]any{"path": "/health", "startup_timeout_s": 1, "extra": true}},
	}
	for _, c := range cases {
		s := valid()
		s[c.field] = c.value
		if _, err := Parse(encode(t, s)); err == nil {
			t.Fatalf("accepted %s=%v", c.field, c.value)
		}
	}
}

func TestProtocolsAndLimits(t *testing.T) {
	for _, protocol := range []string{"websocket", "webrtc", "http_stream"} {
		s := valid()
		s["protocol"] = protocol
		s["gpu"] = map[string]any{"type": "customer-device", "count": 8}
		s["sessions_per_replica"] = 256
		s["session"] = map[string]any{"idle_timeout_s": 3600, "max_duration_s": 86400}
		s["scaling"] = map[string]any{"min_warm": 64, "max_replicas": 64}
		s["recycle"] = "reuse"
		spec, err := Parse(encode(t, s))
		if err != nil || spec.RestartAfterSession() || spec.Capacity() != 256 {
			t.Fatalf("%s: %+v, %v", protocol, spec, err)
		}
	}
}

func TestLoadRefusesOversizeAndMissingFiles(t *testing.T) {
	p := filepath.Join(t.TempDir(), "spec.json")
	if _, err := Load(p); err == nil {
		t.Fatal("missing file accepted")
	}
	if err := os.WriteFile(p, []byte(strings.Repeat(" ", 64*1024+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("oversize load: %v", err)
	}
}

func TestShippedExamplesValidate(t *testing.T) {
	paths, err := filepath.Glob("../../apps/examples/*.json")
	if err != nil || len(paths) == 0 {
		t.Fatalf("no example apps: %v", err)
	}
	for _, path := range paths {
		if _, err := Load(path); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
	}
}

// Base-tier platform code must never branch on a model, engine or protocol vendor name.
func TestAppSpecCodeNamesNoModelOrEngine(t *testing.T) {
	source, err := os.ReadFile("appspec.go")
	if err != nil {
		t.Fatal(err)
	}
	lower := strings.ToLower(string(source))
	for _, name := range []string{"qwen", "minicpm", "vllm", "moshi", "omni", "llama", "whisper"} {
		if strings.Contains(lower, name) {
			t.Fatalf("appspec.go mentions %q", name)
		}
	}
}

func TestResidentReconnectMustOptIntoRestartExplicitly(t *testing.T) {
	s := valid()
	delete(s, "recycle")
	s["session"] = map[string]any{"idle_timeout_s": 30, "max_duration_s": 600, "resident_reconnect": true}
	if _, err := Parse(encode(t, s)); err == nil || !strings.Contains(err.Error(), "restart_after_session") {
		t.Fatalf("resident reconnect accepted the reuse default: %v", err)
	}
}

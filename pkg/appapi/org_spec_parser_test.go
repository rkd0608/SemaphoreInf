package appapi

import (
	"encoding/json"
	"os"
	"testing"
)

func TestHostedDeploysAcceptGPUAppsLocalOrganizationsDoNot(t *testing.T) {
	raw, err := os.ReadFile("../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	var spec map[string]any
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	spec["gpu"] = map[string]any{"type": "h100", "count": 1}
	spec["scaling"] = map[string]any{"min_warm": 2, "max_replicas": 4}
	gpu, _ := json.Marshal(spec)
	hosted, _ := orgSpecParser(true)
	if _, err := hosted("echo", gpu); err != nil {
		t.Fatalf("hosted deploy refused a GPU app with two warm workers: %v", err)
	}
	local, message := orgSpecParser(false)
	if _, err := local("echo", gpu); err == nil || message == "" {
		t.Fatal("a local organization API accepted an app its rollout agent cannot run")
	}
}

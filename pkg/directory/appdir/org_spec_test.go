package appdir

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

func echoSpecJSON(t *testing.T, edit func(*appspec.Spec)) []byte {
	t.Helper()
	raw, err := os.ReadFile("../../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	spec, err := appspec.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	edit(&spec)
	out, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// Organization revisions run on dedicated (prepared) workers, which support GPUs and a warm
// floor above one. Only the fixed two-slot local rollout agent cannot run such apps.
func TestOrgSpecAllowsGPUAndWarmFloorsLocalRolloutsDoNot(t *testing.T) {
	gpu := echoSpecJSON(t, func(s *appspec.Spec) {
		s.GPU = appspec.GPU{Type: "h100", Count: 1}
		s.Scaling.MinWarm, s.Scaling.MaxReplicas = 2, 4
	})
	spec, err := ParseOrgSpec("echo", gpu)
	if err != nil || spec.GPU.Count != 1 || spec.Scaling.MinWarm != 2 {
		t.Fatalf("hosted organization spec refused: %+v %v", spec, err)
	}
	if _, err := ParseLocalOrgSpec("echo", gpu); err == nil {
		t.Fatal("a local rollout accepted a GPU app with two warm workers")
	}
	for name, raw := range map[string][]byte{
		"name mismatch": echoSpecJSON(t, func(s *appspec.Spec) { s.Name = "other" }),
		"not json":      []byte("{"),
	} {
		if _, err := ParseOrgSpec("echo", raw); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

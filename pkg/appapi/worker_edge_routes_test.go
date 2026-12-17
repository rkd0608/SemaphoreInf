package appapi

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// The Nebius worker listener forwards only the routes in infra/terraform/staging/edge.tf and
// answers every other path with a fixed 404. A worker route missing there fails only on Nebius
// workers: weight download progress was lost this way. Every POST route the prepared worker
// calls must be listed; the operator-facing challenge route must not be.
func TestNebiusWorkerEdgeForwardsEveryWorkerRoute(t *testing.T) {
	read := func(path string) string {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	edge := read("../../infra/terraform/staging/edge.tf")
	block := regexp.MustCompile(`(?s)nebius_worker_paths = chunklist\(concat\((.*?)\), 3\)`).FindStringSubmatch(edge)
	if block == nil {
		t.Fatal("nebius_worker_paths not found in edge.tf")
	}
	lists := regexp.MustCompile(`(?s)\[for action in \[(.*?)\] :\s*"([^"]+)\$\{action\}"`).FindAllStringSubmatch(block[1], -1)
	if len(lists) != 2 {
		t.Fatalf("expected the enrollment and agent route lists, found %d", len(lists))
	}
	listed := map[string]bool{}
	for _, l := range lists {
		for _, action := range regexp.MustCompile(`"([^"]+)"`).FindAllStringSubmatch(l[1], -1) {
			listed[l[2]+action[1]] = true
		}
	}

	enrollment := read("worker_enrollment.go")
	operatorOnly := map[string]bool{"challenge": true}
	for _, m := range regexp.MustCompile(`HandleFunc\("POST "\+root\+"/([a-z_/]+)"`).FindAllStringSubmatch(enrollment, -1) {
		route := "/v1/worker-enrollment/*/" + m[1]
		if operatorOnly[m[1]] {
			if listed[route] {
				t.Errorf("operator route %s is reachable from workers", route)
			}
			continue
		}
		if !listed[route] {
			t.Errorf("worker route %s is not forwarded by the Nebius worker listener", route)
		}
	}

	readiness := read("worker_readiness.go")
	start := strings.Index(readiness, "switch path {")
	if start < 0 {
		t.Fatal("agent route switch not found")
	}
	end := strings.Index(readiness[start:], "\n\tdefault:")
	if end < 0 {
		end = len(readiness) - start
	}
	actions := regexp.MustCompile(`case "([a-z_]+)":`).FindAllStringSubmatch(readiness[start:start+end], -1)
	if len(actions) < 10 {
		t.Fatalf("found only %d agent routes", len(actions))
	}
	for _, a := range actions {
		if route := "/v1/agent/" + a[1]; !listed[route] {
			t.Errorf("agent route %s is not forwarded by the Nebius worker listener", route)
		}
	}
}

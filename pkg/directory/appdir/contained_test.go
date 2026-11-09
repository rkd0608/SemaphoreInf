package appdir_test

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// TestS3ContainedAgentServesOnlyItsReceiptVersion rehearses the GPU-provider path on CPU: the
// agent runs "inside" a container allocated for one app version (no Docker), claims exactly
// that version from the registry, supervises the model as a local process and recycles it.
func TestS3ContainedAgentServesOnlyItsReceiptVersion(t *testing.T) {
	c := newCluster(t)
	c.start("api", "api", "--listen", chaosAPI)
	c.waitFor("deploy api", 20*time.Second, func() bool {
		conn, err := net.Dial("tcp", chaosAPI)
		if err == nil {
			_ = conn.Close()
		}
		return err == nil
	})
	sessionKey = c.createTenant("acme")
	single := map[string]any{"scaling": map[string]any{"min_warm": 1, "max_replicas": 1}}
	c.deploy(sessionKey, single)
	var deployed struct {
		Data struct {
			SpecSHA256 string `json:"spec_sha256"`
			Spec       struct {
				Image string `json:"image"`
				Port  int    `json:"port"`
			} `json:"spec"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(c.lastDeploy), &deployed); err != nil || deployed.Data.SpecSHA256 == "" {
		t.Fatalf("deploy response: %v\n%s", err, c.lastDeploy)
	}
	receipt := filepath.Join(t.TempDir(), "receipt.json")
	data, _ := json.Marshal(map[string]string{"run_id": "cpu-rehearsal", "container_id": "local-process", "image": deployed.Data.Spec.Image, "spec_sha256": deployed.Data.SpecSHA256})
	if err := os.WriteFile(receipt, data, 0o600); err != nil {
		t.Fatal(err)
	}
	c.start("c1", "agent", "--id", "c1", "--container-receipt", receipt, "--ttl", chaosTTL.String())
	c.gateway("g1", chaosGatewayA)
	c.waitFor("contained replica ready", 60*time.Second, func() bool { return c.ready() == 1 })

	conn, id := c.open(chaosGatewayA)
	_ = conn.Close(websocket.StatusNormalClosure, "done")
	c.waitFor("usage row", 15*time.Second, func() bool { n, _ := c.usage(id); return n == 1 })
	c.waitFor("process restarted to a new generation", 60*time.Second, func() bool {
		return c.count(`SELECT count(*) FROM app_replicas WHERE state='ready' AND generation=2`) == 1
	})
	c.invariants()

	// A new version needs a new container: this agent retires the old one and never claims it.
	c.deploy(sessionKey, map[string]any{"scaling": map[string]any{"min_warm": 1, "max_replicas": 1}, "session": map[string]any{"idle_timeout_s": 31, "max_duration_s": 3600}})
	live := func() int {
		return c.count(`SELECT count(*) FROM app_replicas WHERE state IN ('starting','ready','draining','recycling')`)
	}
	c.waitFor("old version retired", 30*time.Second, func() bool { return live() == 0 })
	time.Sleep(3 * chaosTTL)
	if n := live(); n != 0 {
		t.Fatalf("contained agent claimed a version its container was not allocated for (%d live)", n)
	}
	c.stop("c1")
	c.stop("g1")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort("127.0.0.1", itoa(deployed.Data.Spec.Port))); err == nil {
		_ = conn.Close()
		t.Fatal("model process still listening after the contained agent stopped")
	}
	c.invariants()
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

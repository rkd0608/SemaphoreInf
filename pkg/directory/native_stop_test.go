package directory_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/semaphoreinf/platform/pkg/admission"
	"github.com/semaphoreinf/platform/pkg/agent"
	"github.com/semaphoreinf/platform/pkg/directory"
	"github.com/semaphoreinf/platform/pkg/placement"
)

// A local native-wire peer exercises the real runner; synthetic admission fixtures
// authorize no GPU placement and are not measured hardware/profile evidence.
func TestPgNativeCloseControlsCapacityRelease(t *testing.T) {
	if os.Getenv("SEMA_TEST_PG") == "" || os.Getenv("SEMA_TEST_PYTHON") == "" {
		t.Skip("Postgres and Python required")
	}
	for _, mode := range []string{"ack", "disconnect", "legacy", "cleanup_failed"} {
		t.Run(mode, func(t *testing.T) {
			lostAck := mode != "ack"
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			db, err := directory.NewPgLedger(ctx, os.Getenv("SEMA_TEST_PG"), 20*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if err := db.ApplyDevelopmentSchema(ctx, "../../infra/migrations"); err != nil {
				t.Fatal(err)
			}
			pool, err := pgxpool.New(ctx, os.Getenv("SEMA_TEST_PG"))
			if err != nil {
				t.Fatal(err)
			}
			defer pool.Close()
			defer func() {
				_, _ = pool.Exec(context.Background(), `TRUNCATE sessions,session_epochs,session_events,metering_ticks,activation_fleet CASCADE`)
			}()
			if err := db.SeedFleet(ctx, placement.FleetSnapshot{Hosts: []placement.Host{{ID: "h", Pool: "p", Zone: "z", GPUClass: "test-fixture", MemoryBytes: 1000, Healthy: true}}}); err != nil {
				t.Fatal(err)
			}
			root, err := filepath.Abs("../..")
			if err != nil {
				t.Fatal(err)
			}
			server := exec.CommandContext(ctx, os.Getenv("SEMA_TEST_PYTHON"), root+"/internal/checkpointtest/engine_wire.py")
			server.Env = os.Environ()
			server.Env = append(server.Env, "SEMA_TEST_NATIVE_CLOSE="+mode)
			out, err := server.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := server.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = server.Process.Kill(); _ = server.Wait() }()
			scanner := bufio.NewScanner(out)
			if !scanner.Scan() {
				t.Fatal("native fixture startup failed")
			}
			model := strings.Repeat("b", 40)
			config := map[string]any{"engine_url": fmt.Sprintf("ws://127.0.0.1:%s/v1/realtime", scanner.Text()), "engine_revision": strings.Repeat("a", 40), "model_revision": model, "session": map[string]string{"model": "protocol-fixture", "playback_commit_policy": "ack_only"}}
			data, err := json.Marshal(config)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "engine.json")
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
			runtime := &agent.PythonRuntime{Lifetime: ctx, RealEngine: true, ModelRevision: model, Absent: func(context.Context, agent.ProcessSpec, directory.Epoch) error { return nil }, Command: func(s agent.ProcessSpec) (string, []string, []string) {
				return os.Getenv("SEMA_TEST_PYTHON"), []string{"-m", "semaphore_runner", "--session", s.SessionID, "--runner", s.RunnerID, "--epoch", fmt.Sprint(s.LeaseEpoch), "--engine-config", path}, os.Environ()
			}}
			defer runtime.Close()
			controller := &agent.ActivationController{Authority: db, Runtime: runtime, AgentID: "a", Clk: agent.ClockFunc(time.Now)}
			req := directory.ActivationRequest{Placement: placement.Request{SessionID: "native-close", ProfileKey: "fixture", Pool: "p", Zone: "z", Transport: "ws"}, TenantID: "tenant", ModelRevision: model, SLOProfile: "test", MemoryPolicy: "bounded", PriceListVersion: 1, OwnerAgent: "a", OwnerRunner: "r"}
			_, err = db.Activate(ctx, 0, req, map[string]admission.Profile{"fixture": {Key: "fixture", GPUClass: "test-fixture", Transport: "ws", Measured: true, FixedBytes: 10, SessionP95Bytes: 10}}, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			if err := controller.Sync(ctx, "tenant", "native-close"); err != nil {
				t.Fatal(err)
			}
			if err := db.RequestClose(ctx, "tenant", "native-close"); err != nil {
				t.Fatal(err)
			}
			err = controller.Sync(ctx, "tenant", "native-close")
			if (err != nil) != lostAck {
				t.Fatal("unexpected native-stop outcome", err)
			}
			session, err := db.ManagedSession(ctx, "tenant", "native-close")
			if err != nil {
				t.Fatal(err)
			}
			fleet, err := db.Fleet(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if lostAck {
				if session.Status != "DRAINING" || len(fleet.Reservations) != 1 || fleet.Hosts[0].ReservedBytes == 0 {
					t.Fatal("unconfirmed native close freed capacity", session.Status, fleet)
				}
			} else if session.Status != "CLOSED" || len(fleet.Reservations) != 0 || fleet.Hosts[0].ReservedBytes != 0 {
				t.Fatal("confirmed native close did not release capacity", session.Status, fleet)
			}
		})
	}
}

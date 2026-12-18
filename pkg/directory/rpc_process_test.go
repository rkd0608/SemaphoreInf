package directory_test

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/semaphoreinf/platform/internal/testpki"
	"github.com/semaphoreinf/platform/pkg/agentrpc"
	"github.com/semaphoreinf/platform/pkg/protocol/agentpb"
)

func TestSeparateProcessAgentRPC(t *testing.T) {
	cpBin, agentBin, dsn := os.Getenv("SEMA_TEST_BIN_CP"), os.Getenv("SEMA_TEST_BIN_AGENT"), os.Getenv("SEMA_TEST_PG")
	if cpBin == "" || agentBin == "" || dsn == "" || os.Getenv("SEMA_TEST_PYTHON") == "" {
		t.Skip("explicit binaries, database and Python required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	defer func() {
		_, _ = pool.Exec(context.Background(), `TRUNCATE sessions,session_epochs,session_events,metering_ticks,activation_fleet CASCADE`)
	}()
	ca := testpki.New(t)
	cpURI, agentURI := "spiffe://semaphore.local/control-plane/cp", "spiffe://semaphore.local/agent/a"
	cp, worker := ca.Leaf(t, cpURI), ca.Leaf(t, agentURI)
	certCP, keyCP, rootCP := cp.Write(t, t.TempDir())
	certAgent, keyAgent, rootAgent := worker.Write(t, t.TempDir())
	address := func() string {
		t.Helper()
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := listener.Addr().String()
		_ = listener.Close()
		return addr
	}
	httpAddr, authorityAddr, agentAddr := address(), address(), address()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("local-process-test-", 3)
	common := []string{"SEMA_CP_URI=" + cpURI, "SEMA_AGENT_URI=" + agentURI}
	start := func(binary string, args, extra []string) *exec.Cmd {
		t.Helper()
		cmd := exec.CommandContext(ctx, binary, args...)
		cmd.Dir = root
		cmd.Env = append(append(os.Environ(), common...), extra...)
		cmd.Stdout = io.Discard
		cmd.Stderr = io.Discard
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if cmd.ProcessState == nil {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			}
		})
		return cmd
	}
	cpProc := start(cpBin, []string{"--dev-agent", "--init-db", "--listen", httpAddr, "--authority-listen", authorityAddr, "--agent-address", agentAddr}, []string{"SEMA_DEV_PG=" + dsn, "SEMA_DEV_API_TOKEN=" + token, "SEMA_RPC_CERT=" + certCP, "SEMA_RPC_KEY=" + keyCP, "SEMA_RPC_CA=" + rootCP})
	agentProc := start(agentBin, []string{"--dev-python", "--listen", agentAddr, "--authority", authorityAddr, "--root", root}, []string{"SEMA_RPC_CERT=" + certAgent, "SEMA_RPC_KEY=" + keyAgent, "SEMA_RPC_CA=" + rootAgent})
	conn, err := agentrpc.Client(agentAddr, cp.Config, agentURI)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	client := agentpb.NewAgentControlServiceClient(conn)
	ready := false
	for i := 0; i < 100; i++ {
		probe, c := context.WithTimeout(ctx, 100*time.Millisecond)
		_, err = client.Execute(probe, &agentpb.ExecuteRequest{})
		c()
		if status.Code(err) == codes.InvalidArgument {
			ready = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !ready {
		t.Fatal("agent executable did not become ready")
	}
	httpClient := &http.Client{Timeout: 6 * time.Second}
	call := func(method, path, body string) (int, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, "http://"+httpAddr+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := httpClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(data)
	}
	// CP can take slightly longer than the agent to initialize its database/HTTP listener.
	for i := 0; i < 100; i++ {
		dial, err := net.DialTimeout("tcp", httpAddr, 50*time.Millisecond)
		if err == nil {
			_ = dial.Close()
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	for range 2 {
		code, body := call("POST", "/v1/sessions", `{"id":"process","model":"fake"}`)
		if code != 200 || !strings.Contains(body, "ACTIVE") {
			t.Fatal("separate agent did not confirm Python readiness", code, body)
		}
	}
	wsURL := "ws://" + httpAddr + "/v1/legacy-realtime/process"
	headers := http.Header{"Authorization": []string{"Bearer " + token}}
	first, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: headers})
	if err != nil {
		t.Fatal(err)
	}
	generate := func(ws *websocket.Conn, epoch float64) {
		t.Helper()
		for _, frame := range []string{`{"type":"input_audio_buffer.append","audio":"AA=="}`, `{"type":"input_audio_buffer.commit"}`} {
			if err := ws.Write(ctx, websocket.MessageText, []byte(frame)); err != nil {
				t.Fatal(err)
			}
		}
		for {
			_, raw, err := ws.Read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var event map[string]any
			_ = json.Unmarshal(raw, &event)
			if event["type"] == "response.output_audio.delta" {
				if event["lease_epoch"] != epoch {
					t.Fatal(event)
				}
				return
			}
		}
	}
	generate(first, 1)
	_ = first.CloseNow()
	second, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: headers})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.CloseNow() }()
	resume, _ := json.Marshal(map[string]any{"type": "session.resume", "resume_token": token, "last_acked_seq": 0})
	if err = second.Write(ctx, websocket.MessageText, resume); err != nil {
		t.Fatal(err)
	}
	_, resumed, err := second.Read(ctx)
	if err != nil || !strings.Contains(string(resumed), "session.resumed") {
		t.Fatal(string(resumed), err)
	}
	generate(second, 2)
	_ = second.CloseNow()
	code, body := call("DELETE", "/v1/sessions/process", "")
	if code != 200 || !strings.Contains(body, "CLOSED") {
		t.Fatal("stop not confirmed", code, body)
	}
	if err = cpProc.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err = cpProc.Wait(); err != nil {
		t.Fatal("control plane shutdown", err)
	}
	if err = agentProc.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err = agentProc.Wait(); err != nil {
		t.Fatal("agent shutdown", err)
	}
	var active int
	if err = pool.QueryRow(ctx, `SELECT count(*) FROM sessions WHERE status!='CLOSED'`).Scan(&active); err != nil || active != 0 {
		t.Fatal("unreleased session", active, err)
	}
}

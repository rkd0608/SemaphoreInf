package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/buildsource"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

func TestRemoteDeployDisconnectRecoveryWithoutDocker(t *testing.T) {
	project := t.TempDir()
	// Source capture ignores these credential-shaped files and private receipts.
	os.WriteFile(filepath.Join(project, "Dockerfile"), []byte("FROM scratch\n"), 0o600)
	os.WriteFile(filepath.Join(project, ".env"), []byte("secret fixture excluded"), 0o600)
	spec := []byte(`{"name":"echo","image":"local/echo:dev","command":["/echo"],"port":8765,"path":"/call","protocol":"websocket","health":{"path":"/health","startup_timeout_s":30},"gpu":{"type":"","count":0},"sessions_per_replica":1,"session":{"idle_timeout_s":60,"max_duration_s":120},"recycle":"reuse","scaling":{"min_warm":1,"max_replicas":1}}`)
	os.WriteFile(filepath.Join(project, "app.json"), spec, 0o600)
	t.Setenv("SEMA_API_KEY", "fixture")
	// An empty PATH makes accidental Docker, BuildKit or shell execution fail.
	t.Setenv("PATH", t.TempDir())
	var registrations, uploads atomic.Int32
	var ready atomic.Bool
	id := "mdp_" + strings.Repeat("a", 64)
	op := func() appdir.OrgManagedDeployment {
		state, reason := "running", "awaiting_executor"
		if ready.Load() {
			state, reason = "succeeded", ""
		}
		return appdir.OrgManagedDeployment{ID: id, App: "echo", State: state, Reason: reason, RevisionID: "rev_fixture", Image: "registry/echo@sha256:" + strings.Repeat("b", 64)}
	}
	var operationKey string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		response := func(v any) { json.NewEncoder(w).Encode(map[string]any{"data": v}) }
		switch {
		case strings.HasSuffix(r.URL.Path, "/build-service"):
			response(map[string]string{"config_sha256": "sha256:" + strings.Repeat("c", 64)})
		case strings.HasSuffix(r.URL.Path, "/source"):
			var request appdir.BuildSourceRequest
			if json.NewDecoder(r.Body).Decode(&request) != nil {
				t.Error("invalid source request")
			}
			for _, file := range request.Source.Files {
				if file.Path == ".env" || strings.HasPrefix(file.Path, ".sema/") {
					t.Error("private source captured", file.Path)
				}
			}
			if r.Header.Get("Idempotency-Key") == "" {
				t.Error("missing request identity")
			}
			if operationKey == "" {
				operationKey = r.Header.Get("Idempotency-Key")
			} else if operationKey != r.Header.Get("Idempotency-Key") {
				t.Error("reconnect changed operation key")
			}
			registrations.Add(1)
			result := op()
			if uploads.Load() == 0 {
				result.Reason = "awaiting_source"
			}
			response(result)
		case strings.HasSuffix(r.URL.Path, "/source-upload"):
			response(appdir.BuildSourceUpload{ID: "bsu_fixture", Token: "bsg_fixture", State: "pending"})
		case strings.HasPrefix(r.URL.Path, "/v1/build-source-uploads/"):
			raw, err := io.ReadAll(r.Body)
			if err != nil || len(raw) == 0 {
				t.Error("missing source bytes", err)
			}
			uploads.Add(1)
			response(map[string]any{"verified": true})
		case strings.HasSuffix(r.URL.Path, "/logs"):
			if r.URL.Query().Get("after") == "-1" {
				response([]appdir.BuildLog{{Sequence: 0, Content: []byte("build output\n")}})
			} else {
				response([]appdir.BuildLog{})
			}
		default:
			response(op())
		}
	}))
	defer server.Close()
	plan := deployPlan{dir: project, name: "echo", org: "org_fixture", raw: spec, build: true, dockerfile: true, timeout: 150 * time.Millisecond, poll: time.Millisecond}
	var out bytes.Buffer
	err := runRemoteDeploy(t.Context(), plan, server.URL, false, &out)
	if err == nil || !strings.Contains(err.Error(), "continues on the server") {
		t.Fatal("client timeout cancelled or lost the operation", err, out.String())
	}
	ready.Store(true)
	out.Reset()
	if err := runRemoteDeploy(t.Context(), plan, server.URL, false, &out); err != nil {
		t.Fatal(err, out.String())
	}
	if registrations.Load() != 1 || uploads.Load() != 1 || !strings.Contains(out.String(), "Live revision") || !strings.Contains(out.String(), "build output") {
		t.Fatal("reconnect did not recover exact work", out.String(), registrations.Load(), uploads.Load())
	}
	receipts, err := filepath.Glob(filepath.Join(project, ".sema", "remote-deployments", "*.json"))
	if err != nil || len(receipts) != 1 {
		t.Fatal(receipts, err)
	}
	raw, err := os.ReadFile(receipts[0])
	if err != nil || bytes.Contains(raw, []byte("bsg_")) {
		t.Fatal("receipt leaked a grant", err)
	}
	var receipt remoteDeployReceipt
	json.Unmarshal(raw, &receipt)
	if receipt.Operation != id || receipt.Key != operationKey {
		t.Fatal("receipt lost operation identity", receipt)
	}
}

func TestRemoteBuildLogsEscapeTerminalControls(t *testing.T) {
	var out bytes.Buffer
	printBuildLog(&out, []byte("hello\x1b]52;c;clipboard\x07\rworld\n"))
	if strings.ContainsAny(out.String(), "\x1b\x07\r") {
		t.Fatal("terminal controls survived", fmt.Sprintf("%q", out.String()))
	}
}

func TestRemoteDeployRefusesInvalidSpecBeforeNetwork(t *testing.T) {
	plan := deployPlan{dir: t.TempDir(), dockerfile: true, build: true, hasArtifacts: true}
	if err := runRemoteDeploy(context.Background(), plan, "http://127.0.0.1:1", false, io.Discard); err == nil {
		t.Fatal(err)
	}
	if _, err := buildsource.Capture(t.Context(), plan.dir, "Dockerfile"); err == nil {
		t.Fatal("missing Dockerfile accepted")
	}
}

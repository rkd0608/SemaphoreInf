package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory"
	"github.com/semaphoreinf/platform/pkg/protocol/sessionpb"
)

func TestManagedPythonLifecycle(t *testing.T) {
	python := os.Getenv("SEMA_TEST_PYTHON")
	if python == "" {
		t.Skip("SEMA_TEST_PYTHON required")
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	lifetime, cancel := context.WithCancel(context.Background())
	defer cancel()
	snapshots := t.TempDir()
	command := func(s ProcessSpec) (string, []string, []string) {
		return python, []string{"-m", "semaphore_runner.testing", "--fake", "--session", s.SessionID, "--runner", s.RunnerID, "--profile", root + "/adapters/profiles/fake_duplex.yaml", "--snapshots", snapshots}, append(os.Environ(), "PYTHONPATH="+root+"/protocol/python:"+root+"/adapters/src:"+root+"/runner/src")
	}
	r := &PythonRuntime{Lifetime: lifetime, Command: command, Absent: func(context.Context, ProcessSpec, directory.Epoch) error { return nil }}
	defer r.Close()
	spec := ProcessSpec{SessionID: "s", RunnerID: "r", LeaseEpoch: 1}
	lease := directory.Epoch{SessionID: "s", OwnerRunner: "r", Epoch: 1, ExpiresAt: time.Now().Add(10 * time.Second)}
	request, closeRequest := context.WithCancel(context.Background())
	if err = r.EnsureReady(request, spec, lease); err != nil {
		t.Fatal(err)
	}
	closeRequest()
	mesh := r.Mesh("s")
	if err = r.AdoptOnly(context.Background(), spec, lease); err != nil {
		t.Fatal("request lifetime leaked to child", err)
	}
	if err = r.EnsureReady(context.Background(), spec, lease); err != nil || r.Mesh("s") != mesh {
		t.Fatal("duplicate process", err)
	}
	if err = r.PublishLease(context.Background(), spec, lease); err != nil {
		t.Fatal(err)
	}
	if err = r.ClaimOutput(spec); err != nil {
		t.Fatal(err)
	}
	if err = r.ClaimOutput(spec); err == nil {
		t.Fatal("resident output was claimed twice")
	}
	if err = r.RelayFrame(context.Background(), spec, &sessionpb.Envelope{SessionId: "other", LeaseEpoch: 1}); err == nil {
		t.Fatal("foreign media frame")
	}
	oldSpec := spec
	nextSpec := spec
	nextSpec.LeaseEpoch = 2
	nextLease := lease
	nextLease.Epoch = 2
	if err = r.Rebind(context.Background(), nextSpec, nextLease); err != nil {
		t.Fatal(err)
	}
	if r.Mesh("s") != mesh {
		t.Fatal("rebind cold started")
	}
	if err = r.Stop(context.Background(), oldSpec); err == nil {
		t.Fatal("old epoch stopped current execution")
	}
	if err = r.Rebind(context.Background(), oldSpec, lease); err == nil {
		t.Fatal("backwards resident rebind")
	}
	if err = r.RelayFrame(context.Background(), oldSpec, &sessionpb.Envelope{SessionId: "s", LeaseEpoch: 1}); err == nil {
		t.Fatal("stale media reached rebound child")
	}
	spec, lease = nextSpec, nextLease
	wrong := spec
	wrong.RunnerID = "wrong"
	if err = r.EnsureReady(context.Background(), wrong, lease); err == nil {
		t.Fatal("wrong identity")
	}
	if err = r.Stop(context.Background(), wrong); err == nil {
		t.Fatal("foreign stop")
	}
	wrong = spec
	wrong.ModelRevision = "different"
	if err = r.AdoptOnly(context.Background(), wrong, lease); err == nil {
		t.Fatal("different model adoption")
	}
	missing := spec
	missing.SessionID = "missing"
	missingLease := lease
	missingLease.SessionID = "missing"
	if err = r.AdoptOnly(context.Background(), missing, missingLease); err == nil {
		t.Fatal("missing active restarted")
	}
	if err = r.Stop(context.Background(), missing); err == nil {
		t.Fatal("unconfirmed stop")
	}
	if r.Mesh("missing") != nil {
		t.Fatal("lookup created a process")
	}
	for range 2 {
		if err = r.Stop(context.Background(), spec); err != nil {
			t.Fatal(err)
		}
	}
	if err = r.EnsureReady(context.Background(), spec, lease); err == nil {
		t.Fatal("dead model silently restarted")
	}
	for _, bad := range []*PythonRuntime{
		{Lifetime: lifetime},
		{Lifetime: lifetime, Command: command, Absent: func(context.Context, ProcessSpec, directory.Epoch) error { return errors.New("registry unavailable") }},
		{Lifetime: lifetime, Command: func(ProcessSpec) (string, []string, []string) { return "/missing/program", nil, nil }, Absent: r.Absent},
	} {
		if err = bad.EnsureReady(context.Background(), spec, lease); err == nil {
			t.Fatal("unsafe start accepted")
		}
	}
}

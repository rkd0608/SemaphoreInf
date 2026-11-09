package agent

import (
	"context"
	"os/exec"
	"strconv"
	"testing"
	"time"
)

func TestContainedReplicaRequiresMatchingOuterReceipt(t *testing.T) {
	spec := echoSpec(t)
	spec.Scaling.MaxReplicas = 1
	digest, err := spec.Digest()
	if err != nil {
		t.Fatal(err)
	}
	receipt := ContainerReceipt{RunID: "test", ContainerID: "outer-owned", Image: spec.Image, SpecSHA256: digest}
	for _, field := range []string{"image", "spec", "id"} {
		bad := receipt
		switch field {
		case "image":
			bad.Image = "other-image"
		case "spec":
			bad.SpecSHA256 = "wrong"
		case "id":
			bad.ContainerID = ""
		}
		if _, err := NewContainedAppReplica(spec, bad, nil, nil); err == nil {
			t.Fatalf("%s mismatch accepted", field)
		}
	}
	r, err := NewContainedAppReplica(spec, receipt, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !r.contained || r.opts.DevCommand || r.supervisor.AfterStop != nil {
		t.Fatal("contained execution was confused with Docker or development mode")
	}
	// Construction with GPU declarations validates the allocation but launches nothing.
	spec.GPU.Type = "allocated-device"
	spec.GPU.Count = 1
	digest, _ = spec.Digest()
	receipt.SpecSHA256 = digest
	if _, err := NewContainedAppReplica(spec, receipt, nil, nil); err == nil {
		t.Fatal("missing GPU allocation accepted")
	}
	if _, err := NewContainedAppReplica(spec, receipt, []string{"0"}, nil); err != nil {
		t.Fatal(err)
	}
}

func TestContainedReplicaCPUProcessRecycle(t *testing.T) {
	spec := echoSpec(t)
	t.Setenv("SEMA_APP_CONTROL_TOKEN", "unit-private-control")
	t.Setenv("SEMA_APP_SESSION_TOKEN", "unit-private-session")
	spec.Command[3] = "import os\nassert os.getenv('SEMA_APP_CONTROL_TOKEN') is None\nassert os.getenv('SEMA_APP_SESSION_TOKEN') is None\n" + spec.Command[3]
	spec.Scaling.MaxReplicas = 1
	spec.Port = freePort(t)
	spec.Env = []string{"PORT=" + strconv.Itoa(spec.Port)}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	spec.Command[0] = python
	digest, _ := spec.Digest()
	r, err := NewContainedAppReplica(spec, ContainerReceipt{RunID: "test", ContainerID: "unit-assertion-not-image-proof", Image: spec.Image, SpecSHA256: digest}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := r.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	if err := r.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	first := echoInstance(t, r.Endpoint())
	assertEcho(t, r.Endpoint())
	if err := r.Recycle(context.Background()); err != nil {
		t.Fatal(err)
	}
	if echoInstance(t, r.Endpoint()) == first {
		t.Fatal("contained process did not restart")
	}
	// This host-side test proves lifecycle only; the actual image proof runs in Docker.
}

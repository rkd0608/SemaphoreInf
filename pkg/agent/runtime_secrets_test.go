package agent

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

func TestDockerReapsOnlyOwnedRuntimeSecretVolumes(t *testing.T) {
	if os.Getenv("SEMA_TEST_EXACT_IMAGE_PROOF") == "" {
		t.Skip("set SEMA_TEST_EXACT_IMAGE_PROOF to enable local exact Docker tests")
	}
	const ownerLabel = "semaphore.agent"
	const verificationLabel = "semaphore.verification=core02a-image-20261112"
	r, err := NewAppReplica(echoSpec(t), AppReplicaOptions{HostPort: freePort(t)})
	if err != nil {
		t.Fatal(err)
	}
	owner := r.name + "-agent"
	r.opts.Labels[ownerLabel] = owner
	r.opts.Labels["semaphore.verification"] = "core02a-image-20261112"
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 15*time.Second)
		defer stop()
		if err := r.removeRuntimeSecrets(cleanup); err != nil {
			t.Errorf("clean local helper and volume: %v", err)
		}
	})
	if err := r.createSecretHelper(ctx); err != nil {
		t.Fatal(err)
	}
	other := r.name + "-unrelated"
	if _, err := r.docker(ctx, "volume", "create", "--label", ownerLabel+"="+owner, "--label", verificationLabel, other); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 15*time.Second)
		defer stop()
		if _, err := r.docker(cleanup, "volume", "rm", other); err != nil {
			t.Errorf("clean unrelated fixture volume: %v", err)
		}
	})
	if count, err := ReapLabelled(ctx, "docker", ownerLabel, owner); err != nil || count != 1 {
		t.Fatalf("reap the stopped helper: count=%d err=%v", count, err)
	}
	if err := ReapSecretVolumes(ctx, "docker", ownerLabel, owner); err != nil {
		t.Fatal(err)
	}
	left, err := r.docker(ctx, "volume", "ls", "--quiet", "--filter", "label="+ownerLabel+"="+owner)
	if err != nil || strings.TrimSpace(left) != other {
		t.Fatalf("reaper did not preserve only the unrelated volume: %v", err)
	}
}

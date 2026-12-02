package agent

import (
	"os"
	"strings"
	"testing"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// A placement mirror changes only where the image is pulled from: create receives the mirror
// reference, and the container is still checked against the verified digests (ADR-112).
func TestAppReplicaCreatesFromThePlacementMirror(t *testing.T) {
	spec := echoSpec(t)
	manifest := "sha256:" + strings.Repeat("b", 64)
	image := appspec.ResolvedImage{
		Reference: "python@" + manifest, ConfigDigest: "sha256:" + strings.Repeat("c", 64),
		Platform: appspec.ExactImagePlatform, PullReference: "cr.example.test/placement/python@" + manifest,
	}
	docker := t.TempDir() + "/docker"
	script := `#!/bin/sh
case "$1" in
    create)
        case " $* " in
            *" ` + image.PullReference + ` "*) ;;
            *) exit 1 ;;
        esac
        printf '%064d\n' 1
        ;;
    inspect) printf '[{"Image":"sha256:%064d"}]\n' 2 ;;
    *) exit 1 ;;
esac
`
	if err := os.WriteFile(docker, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	replica, err := NewAppReplica(spec, AppReplicaOptions{HostPort: freePort(t), Docker: docker, ResolvedImage: &image})
	if err != nil {
		t.Fatal(err)
	}
	// Reaching the identity check proves create used the mirror; the fake then reports a
	// foreign image, which is still refused.
	if err := replica.Start(t.Context()); err == nil || !strings.Contains(err.Error(), "differs from the verified manifest and config digests") {
		t.Fatalf("mirror create or identity check: %v", err)
	}
	bad := image
	bad.PullReference = "cr.example.test/placement/python@sha256:" + strings.Repeat("d", 64)
	if _, err := NewAppReplica(spec, AppReplicaOptions{HostPort: freePort(t), Docker: docker, ResolvedImage: &bad}); err == nil {
		t.Fatal("a mirror with another digest was accepted")
	}
}

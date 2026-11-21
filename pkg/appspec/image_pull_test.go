package appspec

import (
	"strings"
	"testing"
)

func TestResolvedImagePullReferenceKeepsTheVerifiedDigest(t *testing.T) {
	manifest := "sha256:" + strings.Repeat("a", 64)
	source := "registry.example.test/team/voice@sha256:" + strings.Repeat("b", 64)
	r := ResolvedImage{
		Reference: "registry.example.test/team/voice@" + manifest, ConfigDigest: "sha256:" + strings.Repeat("c", 64),
		Platform: ExactImagePlatform,
	}
	if err := r.ValidateFor(source); err != nil {
		t.Fatal(err)
	}
	if got := r.Pull(); got != r.Reference {
		t.Fatalf("pull without a mirror: %q", got)
	}
	// A placement mirror in another registry, same manifest digest.
	r.PullReference = "cr.eu-north1.nebius.cloud/reg/voice@" + manifest
	if err := r.ValidateFor(source); err != nil {
		t.Fatalf("placement mirror refused: %v", err)
	}
	if got := r.Pull(); got != r.PullReference {
		t.Fatalf("pull with a mirror: %q", got)
	}
	for _, bad := range []string{
		"cr.eu-north1.nebius.cloud/reg/voice@sha256:" + strings.Repeat("d", 64), // another digest
		"cr.eu-north1.nebius.cloud/reg/voice:latest",                            // unpinned
	} {
		r.PullReference = bad
		if r.ValidateFor(source) == nil {
			t.Fatalf("pull reference %q accepted", bad)
		}
	}
}

package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNebiusRegistryAuthUsesTheVMsRotatingToken(t *testing.T) {
	token := filepath.Join(t.TempDir(), "token")
	auth := NebiusRegistryAuth(token)
	mirror := "cr.eu-north1.nebius.cloud/e00registry/voice@sha256:" + strings.Repeat("a", 64)
	// No attached service account yet: a Nebius mirror cannot be pulled.
	if _, ok, err := auth(mirror); !ok || err == nil {
		t.Fatalf("missing token: ok=%t err=%v", ok, err)
	}
	if err := os.WriteFile(token, []byte("v1.first-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, ok, err := auth(mirror)
	if err != nil || !ok || got.Server != "cr.eu-north1.nebius.cloud" || got.Username != "iam" || got.Token != "v1.first-token" {
		t.Fatalf("auth %+v ok=%t err=%v", got, ok, err)
	}
	if got.Validate() != nil {
		t.Fatal("credential does not validate")
	}
	// The token is read at every pull, so a rotated token is used without a restart.
	if err := os.WriteFile(token, []byte("v1.rotated"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := auth(mirror); got.Token != "v1.rotated" {
		t.Fatalf("rotated token not used: %q", got.Token)
	}
	// Another registry never receives the Nebius token.
	for _, other := range []string{
		"123456789012.dkr.ecr.us-east-1.amazonaws.com/voice@sha256:" + strings.Repeat("a", 64),
		"cr.eu-north1.nebius.cloud.evil.example/voice@sha256:" + strings.Repeat("a", 64),
		"python@sha256:" + strings.Repeat("a", 64),
	} {
		if got, ok, err := auth(other); ok || err != nil || got.Token != "" {
			t.Fatalf("%s received a Nebius credential: %+v %t %v", other, got, ok, err)
		}
	}
	// An oversized or multi-line token file is refused.
	if err := os.WriteFile(token, []byte(strings.Repeat("x", 70000)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := auth(mirror); err == nil {
		t.Fatal("oversized token accepted")
	}
}

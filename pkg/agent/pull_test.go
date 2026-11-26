package agent

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appsecret"
)

// A fake runtime records the --config directory's contents during the pull, proving the
// credentials reach only that private directory and are removed afterwards.
func TestPullWithAuthUsesAPrivateConfigAndRemovesIt(t *testing.T) {
	dir := t.TempDir()
	record := filepath.Join(dir, "record")
	fake := filepath.Join(dir, "docker")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + record + "\ncat \"$2/config.json\" >> " + record + "\necho >> " + record + "\nstat -f %Lp \"$2\" >> " + record + " 2>/dev/null || stat -c %a \"$2\" >> " + record + "\n"
	if err := os.WriteFile(fake, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	auth := appsecret.RegistryAuth{Server: "registry.example", Username: "bot", Token: "tok-123"}
	if err := PullWithAuth(context.Background(), fake, "registry.example/acme/model@sha256:abc", auth); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(data), "\n")
	if lines[0] != "--config" || lines[2] != "pull" || lines[3] != "--quiet" || lines[4] != "registry.example/acme/model@sha256:abc" {
		t.Fatalf("runtime args %q", lines[:5])
	}
	want := base64.StdEncoding.EncodeToString([]byte("bot:tok-123"))
	if !strings.Contains(string(data), want) || !strings.Contains(string(data), "registry.example") {
		t.Fatal("credentials not written to the private config")
	}
	if !strings.Contains(string(data), "\n700\n") {
		t.Fatalf("config directory is not 0700:\n%s", data)
	}
	if _, err := os.Stat(lines[1]); !os.IsNotExist(err) {
		t.Fatal("private config directory was not removed")
	}
	if err := PullWithAuth(context.Background(), fake, "bad image", auth); err == nil {
		t.Fatal("accepted an unsafe image reference")
	}
}

func TestPrivatePullRespectsCallerCancellation(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "docker")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\nexec sleep 10\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	auth := appsecret.RegistryAuth{Server: "registry.example", Username: "bot", Token: "private"}
	if err := PullWithAuth(ctx, fake, "registry.example/model@sha256:abc", auth); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected the caller's deadline, got %v", err)
	}
}

func TestPrivatePullReportsAClassWithoutRegistryOutput(t *testing.T) {
	for message, want := range map[string]string{
		"write layer: no space left on device": "exhausted worker disk space",
		"unauthorized: bearer private-token":   "registry refused private image access",
		"manifest unknown":                     "manifest unavailable for worker platform",
		"remote TLS handshake timeout":         "could not reach the private image registry",
		"unknown failure private-token":        "private image pull failed",
	} {
		err := privatePullFailure([]byte(message))
		if !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "private-token") {
			t.Fatalf("unexpected diagnostic %q", err)
		}
	}
}

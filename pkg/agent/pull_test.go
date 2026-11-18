package agent

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
	if lines[0] != "--config" || lines[2] != "pull" || lines[3] != "registry.example/acme/model@sha256:abc" {
		t.Fatalf("runtime args %q", lines[:4])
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

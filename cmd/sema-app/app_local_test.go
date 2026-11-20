package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/loadtest"
)

func TestInitWebSocketStarter(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "new-project")
	args := []string{"--dir", dir, "starter-test"}
	if err := runAppInit(args, io.Discard); err != nil {
		t.Fatal(err)
	}
	read := func(name string) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	spec, err := appspec.Parse(read("app.json"))
	if err != nil || spec.Name != "starter-test" || spec.Protocol != "websocket" ||
		len(spec.Command) != 4 || !bytes.Equal([]byte(spec.Command[3]), read("server.py")) {
		t.Fatalf("starter app spec: %v", err)
	}
	var proof appspec.ImageProof
	if err := json.Unmarshal(read("image-proof.json"), &proof); err != nil {
		t.Fatal(err)
	}
	if image, err := proof.Resolve(spec.Image); err != nil || image.Reference != spec.Image {
		t.Fatalf("starter image proof: %v", err)
	}
	if !bytes.HasPrefix(read("Dockerfile"), []byte("FROM "+spec.Image+"\n")) {
		t.Fatal("Dockerfile image differed from the app spec")
	}
	if string(read(".dockerignore")) != "*\n!server.py\n" {
		t.Fatal("starter did not limit the Docker build context to app source")
	}
	if _, err := loadtest.LoadWebSocketFixture(filepath.Join(dir, "fixture.json")); err != nil {
		t.Fatal(err)
	}
	clientPath := filepath.Join(dir, "client.sh")
	clientInfo, err := os.Stat(clientPath)
	if err != nil || clientInfo.Mode().Perm()&0o111 == 0 {
		t.Fatalf("starter client is not executable: %v", err)
	}
	if err := os.WriteFile(clientPath, []byte("keep this local edit"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := runAppInit(args, io.Discard); err == nil || string(read("client.sh")) != "keep this local edit" {
		t.Fatal("init overwrote an existing project")
	}
}

func TestAppTestCredentialRouting(t *testing.T) {
	local := strings.Repeat("a", 32)
	grant := "sg_" + strings.Repeat("b", 64)
	for _, tc := range []struct{ url, want string }{
		{"ws://127.0.0.1:8080/v1/apps/test/sessions", local},
		{"wss://apps.example.test/v1/apps/test/sessions?format=raw", grant},
		{"ws://apps.example.test/v1/apps/test/sessions", ""},
		{"wss://apps.example.test/v1/apps/test/sessions?session_grant=redacted", ""},
		{"wss://apps.example.test/v1/apps/test/sessions?mode=" + grant, ""},
	} {
		got, err := appTestCredential(tc.url, local, grant)
		if got != tc.want || (err != nil) != (tc.want == "") {
			t.Fatalf("credential route outcome differed: %v", err)
		}
	}
}

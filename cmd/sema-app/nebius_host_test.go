package main

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/provider/nebiusprov"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNebiusHostBootstrapAndRawCredential(t *testing.T) {
	p := nebiusprov.RetainedHostProfile{Machine: nebiusprov.Profile{Private: true, WorkerPath: "link", Project: "project-one", Region: "eu-north1", Subnet: "subnet-one", SecurityGroup: "group-one", Platform: "cpu-d3", Preset: "2vcpu-8gb", ImageID: "image-one", DiskGiB: 40, ControlURL: "https://api.example.test", AgentPath: "/opt/semaphore/sema-app", AgentSHA256: strings.Repeat("a", 64), AppPort: 18080, IngressPort: 18443}, NetworkID: "network-one", NetworkPolicySHA256: strings.Repeat("b", 64)}
	id, place := p.Identity()
	c := sharedWorkerConfig{ControlURL: p.Machine.ControlURL, Host: "host-one", Ref: "instance-one", Profile: id, Placement: place, AgentSHA256: p.Machine.AgentSHA256, HostEpoch: 1, Resources: appdir.HostResources{CPUMilli: 1000, MemoryBytes: 1 << 30, DiskBytes: 10 << 30}, ArtifactRoot: "/var/lib/semaphore/artifacts", StateFile: "/var/lib/semaphore/host/state.json", LaunchCredentialFile: "/var/lib/semaphore/host/launch-credential"}
	key := bytes.Repeat([]byte{9}, 32)
	script, err := renderNebiusHostBootstrap(p, c, key)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(c)
	if !strings.Contains(script, base64.StdEncoding.EncodeToString(raw)) || !strings.Contains(script, "systemctl enable --now sema-host.service") || !strings.Contains(script, "sha256sum -c") {
		t.Fatal("bootstrap missing frozen input or supervisor")
	}
	credential := nebiusprov.HostLaunchCredential(key, c.Host)
	encoded := hex.EncodeToString(credential)
	if !strings.Contains(script, base64.StdEncoding.EncodeToString([]byte(encoded))) {
		t.Fatal("credential omitted")
	}
	path := filepath.Join(t.TempDir(), "credential")
	if err := os.WriteFile(path, []byte(encoded), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := readHostLaunchCredential(path)
	if err != nil || !bytes.Equal(got, credential) {
		t.Fatal("credential not decoded to raw bytes")
	}
	changed := c
	changed.Ref = "instance-other"
	if c.digest() != changed.digest() {
		t.Fatal("provider ref enters precreate digest")
	}
	changed = c
	changed.StateFile = "/tmp/state"
	if _, err := renderNebiusHostBootstrap(p, changed, key); err == nil {
		t.Fatal("unreviewed path accepted")
	}
	changed = c
	changed.Profile = "wrong"
	if _, err := renderNebiusHostBootstrap(p, changed, key); err == nil {
		t.Fatal("wrong profile accepted")
	}
}
func TestNebiusHostObserverDisabledAndOfflineRefusal(t *testing.T) {
	touched := false
	v, err := nebiusHostVerifier(func(k string) string {
		if k != "SEMA_HOST_NEBIUS_PROFILE_FILE" {
			touched = true
		}
		return ""
	})
	if err != nil || v != nil || touched {
		t.Fatal("disabled observer loaded credentials")
	}
	path := filepath.Join(t.TempDir(), "profile.json")
	os.WriteFile(path, []byte(`{"machine":{},"unknown":true}`), 0600)
	_, err = nebiusHostVerifier(func(k string) string {
		if k == "SEMA_HOST_NEBIUS_PROFILE_FILE" {
			return path
		}
		touched = true
		return ""
	})
	if err == nil || touched {
		t.Fatal("invalid profile loaded credentials")
	}
}

package nebiusprov

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/semaphoreinf/platform/pkg/appspec"
	"go.yaml.in/yaml/v3"
)

func TestCloudConfigRunsThePinnedAgent(t *testing.T) {
	dir := t.TempDir()
	p := fakeProfile()
	p.AgentPath = filepath.Join(dir, "agent")
	agent := []byte("#!/bin/sh\n[ \"$1\" = prepared-worker ] && [ \"$2\" = --enroll-self ] && echo test-agent-started\n")
	if err := os.WriteFile(p.AgentPath, agent, 0700); err != nil {
		t.Fatal(err)
	}
	p.AgentSHA256 = fmt.Sprintf("%x", sha256.Sum256(agent))
	l := &Launcher{profile: p, launchKey: fakeLaunchKey}
	data, err := l.UserData("cluster-a-0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		WriteFiles []struct{ Path, Owner, Permissions, Content string } `yaml:"write_files"`
		RunCmd     [][]string                                           `yaml:"runcmd"`
	}
	if err := yaml.Unmarshal([]byte(data), &config); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(data, "#cloud-config\n") || len(config.WriteFiles) != 1 || len(config.RunCmd) != 1 {
		t.Fatal("expected one cloud-config file and launch command")
	}
	file := config.WriteFiles[0]
	if file.Owner != "root:root" || file.Permissions != "0600" || len(config.RunCmd[0]) != 2 ||
		config.RunCmd[0][0] != "/bin/sh" || config.RunCmd[0][1] != file.Path {
		t.Fatal("cloud-init must pass the private non-executable worker script to the shell")
	}
	script := strings.NewReplacer("/var/lib/semaphore", filepath.Join(dir, "var"), "/run/semaphore", filepath.Join(dir, "run")).Replace(file.Content)
	bootstrap := filepath.Join(dir, "bootstrap")
	if err := os.WriteFile(bootstrap, []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(config.RunCmd[0][0], bootstrap).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "test-agent-started") {
		t.Fatalf("bootstrap did not invoke the pinned worker: %v", err)
	}
	if _, err := os.Stat(bootstrap); !os.IsNotExist(err) {
		t.Fatal("bootstrap script still exists after launch")
	}
}

func TestGPUUserDataPinsRuntimeProfileBeforeEnrollment(t *testing.T) {
	p := fakeProfile()
	p.GPU = appspec.GPU{Type: "L40S", Count: 1}
	p.Platform, p.Preset = "gpu-l40s-a", "1gpu-8vcpu-32gb"
	p.GPUProfilePath = "/opt/semaphore/gpu-profile.json"
	p.GPUProfileSHA256 = strings.Repeat("b", 64)
	l := &Launcher{profile: p, launchKey: fakeLaunchKey}
	script, err := l.UserData("cluster-a-0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{p.GPUProfileSHA256, "--gpu-profile '" + p.GPUProfilePath + "'"} {
		if !strings.Contains(script, want) {
			t.Fatalf("GPU bootstrap lacks %q", want)
		}
	}
	if strings.Index(script, p.GPUProfileSHA256) > strings.Index(script, "exec") {
		t.Fatal("runtime profile must be verified before the agent starts")
	}
	p.GPUProfileSHA256 = ""
	if p.Validate() == nil {
		t.Fatal("GPU profile without runtime pin admitted")
	}
	p = fakeProfile()
	p.GPUProfilePath = "/opt/semaphore/gpu-profile.json"
	p.GPUProfileSHA256 = strings.Repeat("b", 64)
	if p.Validate() == nil {
		t.Fatal("CPU profile with GPU runtime pin admitted")
	}
}

package ec2prov

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/semaphoreinf/platform/pkg/agent"
	"github.com/semaphoreinf/platform/pkg/appspec"
)

// A CPU worker on a stock image prepares Docker before the agent runs, and runs only the
// downloaded release that matches the pinned digest.
func TestStockImageWorkerPreparesDockerAndDownloadsThePinnedAgent(t *testing.T) {
	creds := aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) { return aws.Credentials{}, nil })
	p := launchProfile()
	p.AgentURL = "https://get.example.test/agent/sema-app"
	l, err := NewLauncher(p, creds)
	if err != nil {
		t.Fatal(err)
	}
	script, err := l.UserData("alloc-1")
	if err != nil {
		t.Fatal(err)
	}
	order := []string{
		"'https://get.example.test/agent/sema-app'",
		"dnf -y -q --setopt=tsflags=nodocs --disableplugin=generate_completion_cache install docker pigz",
		`{"userns-remap":"default","no-new-privileges":true,"max-concurrent-downloads":6}`,
		"systemctl enable --now docker",
		"docker pull --platform linux/amd64 '" + agent.WorkerHelperImage + "'",
		`wait "$download"`,
		"echo '" + p.AgentSHA256 + `  '"$agent.download" | sha256sum -c -`,
		`mv -f "$agent.download" "$agent"`,
		"echo '" + p.AgentSHA256 + `  '"$agent" | sha256sum -c -`,
		`exec "$agent" prepared-worker`,
	}
	at := 0
	for _, step := range order {
		i := strings.Index(script[at:], step)
		if i < 0 {
			t.Fatalf("user data lacks %q after offset %d:\n%s", step, at, script)
		}
		at += i + len(step)
	}
	if strings.Contains(script, p.AgentPath) {
		t.Fatalf("a downloaded agent must not run the baked path:\n%s", script)
	}
	path := filepath.Join(t.TempDir(), "user-data.sh")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("sh", "-n", path).CombinedOutput(); err != nil {
		t.Fatalf("user data is not valid sh: %v %s", err, out)
	}
}

func TestBakedImageWorkerKeepsItsAgentPath(t *testing.T) {
	creds := aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) { return aws.Credentials{}, nil })
	l, err := NewLauncher(launchProfile(), creds)
	if err != nil {
		t.Fatal(err)
	}
	script, err := l.UserData("alloc-1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(script, "agent='/opt/semaphore/sema-app'") || strings.Contains(script, "dnf ") || strings.Contains(script, "curl -fsS") {
		t.Fatalf("a prepared image must run its baked agent without setup:\n%s", script)
	}
}

func TestAgentURLMustBePlainHTTPSAndCPUOnly(t *testing.T) {
	for _, raw := range []string{
		"http://get.example.test/agent", "https://get.example.test/a'b", "https://get.example.test/a?x=1",
		"https://user@get.example.test/a", "https:///a", "https://get.example.test/$(id)",
	} {
		p := launchProfile()
		p.AgentURL = raw
		if p.Validate() == nil {
			t.Errorf("agent_url %q accepted", raw)
		}
	}
	p := launchProfile()
	p.AgentURL = "https://get.example.test/agent"
	p.GPU = appspec.GPU{Type: "H100", Count: 1}
	p.GPUProfilePath, p.GPUProfileSHA256 = "/etc/semaphore/gpu-profile.json", strings.Repeat("b", 64)
	if p.Validate() == nil {
		t.Error("a GPU profile with agent_url was accepted")
	}
}

func TestPreparedRuntimeCPU(t *testing.T) {
	p := launchProfile()
	p.PreparedRuntime = true
	if p.Validate() == nil {
		t.Fatal("missing agent download accepted")
	}
	p.AgentURL = "https://get.example.test/agent"
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	if !p.acceptsPublisher(p.Account, "runtime", false) || p.acceptsPublisher("137112412989", "al2023-ami-foo", true) || p.acceptsPublisher("foreign", "runtime", false) {
		t.Fatal("prepared runtime must be private and owned")
	}
	script := agentSetup(p)
	if strings.Contains(script, "dnf ") || strings.Contains(script, "daemon.json") {
		t.Fatal("reinstalled Docker")
	}
	for _, v := range []string{"test -f /opt/semaphore/runtime-v1", "docker image inspect '" + agent.WorkerHelperImage + "'", p.AgentURL, p.AgentSHA256, "sha256sum -c -"} {
		if !strings.Contains(script, v) {
			t.Fatalf("missing %q", v)
		}
	}
	cmd := exec.Command("sh", "-n")
	cmd.Stdin = strings.NewReader(script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("invalid prepared bootstrap: %s", out)
	}
}

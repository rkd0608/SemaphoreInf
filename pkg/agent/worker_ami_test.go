package agent

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// The prepared-worker AMI must pre-pull exactly the helper image the agent pins, verify the
// trusted agent digest, and carry no credential material.
func TestWorkerAMIProvisioningMatchesTheAgentPins(t *testing.T) {
	const path = "../../infra/worker-ami/provision.sh"
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	script := string(raw)
	if out, err := exec.Command("sh", "-n", path).CombinedOutput(); err != nil {
		t.Fatalf("provisioning script is not valid sh: %v %s", err, out)
	}
	if !strings.Contains(script, "helper='"+WorkerHelperImage+"'") {
		t.Fatal("the AMI pre-pulls a different helper image than the agent pins")
	}
	for _, must := range []string{
		`sha256sum -c -`, "systemctl enable amazon-ssm-agent", "rm -f /root/.ssh/authorized_keys",
		`/opt/semaphore/sema-app worker-preflight`,
		`"userns-remap": "default"`, `"no-new-privileges": true`,
		`nvidia-ctk runtime configure --runtime=docker`, `nvidia-ctk cdi generate`,
		`NVIDIA_DRIVER_SHA256`, `NVIDIA_TOOLKIT_SHA256`, `/etc/semaphore/gpu-profile.json`,
		// The toolkit tarball holds RPMs; they are installed, never unpacked over /.
		`dnf -y install $toolkit_rpms`, `nvidia-container-toolkit-base nvidia-container-toolkit`,
	} {
		if !strings.Contains(script, must) {
			t.Fatalf("provisioning lacks %q", must)
		}
	}
	if strings.Contains(script, `tar -xzf "$NVIDIA_TOOLKIT_SOURCE" -C /`) {
		t.Fatal("the toolkit tarball (RPM packages) must not be unpacked over the root filesystem")
	}
	if regexp.MustCompile(`(?i)(aws_secret|access_key|session_token|SEMA_APP_ADMIN|SEMA_WORKER_ARTIFACT_TOKEN|AKIA[0-9A-Z]{16}|BEGIN [A-Z ]*PRIVATE KEY)`).MatchString(script) {
		t.Fatal("provisioning script references credential material")
	}
}

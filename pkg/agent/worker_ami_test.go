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
	if !strings.Contains(script, "helper='python@"+secretHelperManifest+"'") {
		t.Fatal("the AMI pre-pulls a different helper image than the agent pins")
	}
	for _, must := range []string{`sha256sum -c -`, "systemctl enable amazon-ssm-agent", "rm -f /root/.ssh/authorized_keys",
		// App containers are created with --init; the image build must prove the runtime has it.
		`docker run --rm --init --network none --platform linux/amd64 "$helper" true`,
		// CORE-02c (ADR-069): container root is an unprivileged host user, and the build fails
		// unless the daemon proves it.
		`"userns-remap": "default"`, `"no-new-privileges": true`, `grep -q 'name=userns'`,
		`cat /proc/self/uid_map`} {
		if !strings.Contains(script, must) {
			t.Fatalf("provisioning lacks %q", must)
		}
	}
	if regexp.MustCompile(`(?i)(aws_secret|access_key|session_token|SEMA_APP_ADMIN|SEMA_WORKER_ARTIFACT_TOKEN|AKIA[0-9A-Z]{16}|BEGIN [A-Z ]*PRIVATE KEY)`).MatchString(script) {
		t.Fatal("provisioning script references credential material")
	}
}

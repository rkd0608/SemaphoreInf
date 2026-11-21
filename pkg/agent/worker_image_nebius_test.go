package agent

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const nebiusProvision = "../../infra/worker-image-nebius/provision.sh"

// The Nebius worker image (P22-B3/B2) pins the same helper as the agent, verifies the trusted
// agent, keeps the container hardening, regenerates GPU CDI specs per VM and carries no secret.
func TestNebiusWorkerImageMatchesTheAgentPins(t *testing.T) {
	raw, err := os.ReadFile(nebiusProvision)
	if err != nil {
		t.Fatal(err)
	}
	script := string(raw)
	if out, err := exec.Command("sh", "-n", nebiusProvision).CombinedOutput(); err != nil {
		t.Fatalf("provisioning script is not valid sh: %v %s", err, out)
	}
	if !strings.Contains(script, "helper='"+WorkerHelperImage+"'") {
		t.Fatal("the Nebius image pre-pulls a different helper image than the agent pins")
	}
	for _, must := range []string{
		`sha256sum -c -`, `"userns-remap": "default"`, `"no-new-privileges": true`, `"cdi": true`,
		`/opt/semaphore/sema-app worker-preflight`, `--gpu-profile "$WORKER_GPU_PROFILE"`,
		"nvidia-ctk runtime configure --runtime=docker", "ExecStart=/usr/bin/nvidia-ctk cdi generate",
		"Before=docker.service", "rm -f /root/.ssh/authorized_keys", "nvidia-container-toolkit=$NVIDIA_TOOLKIT_VERSION",
	} {
		if !strings.Contains(script, must) {
			t.Fatalf("provisioning lacks %q", must)
		}
	}
	if regexp.MustCompile(`(?i)(aws_secret|access_key|session_token|SEMA_APP_ADMIN|SEMA_WORKER_ARTIFACT_TOKEN|SEMA_NEBIUS_LAUNCH|AKIA[0-9A-Z]{16}|BEGIN [A-Z ]*PRIVATE KEY)`).MatchString(script) {
		t.Fatal("provisioning script references credential material")
	}
}

// simulatedHostStubs stands in for the package manager, init system, Docker and the NVIDIA tools
// on a simulated host. Each records its arguments; the fake agent records its preflight.
const simulatedHostStubs = `
log() { printf '%s\n' "$*" >> /sim/calls; }
for tool in apt-get systemctl docker nvidia-ctk curl gpg cloud-init; do
  cat > /sim/bin/$tool <<EOF
#!/bin/sh
printf '%s %s\n' $tool "\$*" >> /sim/calls
if [ $tool = nvidia-ctk ] && [ "\$1" = cdi ]; then mkdir -p /etc/cdi; echo cdi > /etc/cdi/nvidia.yaml; fi
if [ $tool = gpg ]; then cat >/dev/null; for a in "\$@"; do o=\$a; done; : > "\$o"; fi
EOF
done
cat > /sim/bin/install <<'EOF'
#!/bin/sh
dir=0; mode=; src=; dst=
while [ $# -gt 0 ]; do
  case "$1" in -d) dir=1 ;; -m) mode=$2; shift ;; -o|-g) shift ;; *) if [ -z "$src" ]; then src=$1; else dst=$1; fi ;; esac
  shift
done
if [ $dir = 1 ]; then mkdir -p "$src" ${dst:+"$dst"}; [ -n "$mode" ] && chmod "$mode" "$src"; exit 0; fi
cp "$src" "$dst" && chmod "$mode" "$dst"
EOF
chmod +x /sim/bin/*
`

func runSimulatedHost(t *testing.T, gpu bool, agentDigest string) (string, error) {
	t.Helper()
	dir := t.TempDir()
	agentBody := "#!/bin/sh\nprintf 'agent %s\\n' \"$*\" >> /sim/calls\n"
	if err := os.WriteFile(filepath.Join(dir, "sema-app"), []byte(agentBody), 0o755); err != nil {
		t.Fatal(err)
	}
	if agentDigest == "" {
		agentDigest = fmt.Sprintf("%x", sha256.Sum256([]byte(agentBody)))
	}
	script, err := os.ReadFile(nebiusProvision)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "provision.sh"), script, 0o644); err != nil {
		t.Fatal(err)
	}
	env := "AGENT_SOURCE=/upload/sema-app AGENT_SHA256=" + agentDigest
	if gpu {
		if err := os.WriteFile(filepath.Join(dir, "gpu.json"), []byte(`{"driver_version":"570"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		env += " WORKER_GPU_PROFILE=/upload/gpu.json NVIDIA_TOOLKIT_VERSION=1.17.8-1"
	}
	// The run happens on a throwaway copy of the pinned helper image, with no network.
	host := `set -e
mkdir -p /sim/bin /root/.ssh /etc/apt/sources.list.d /usr/bin && : > /sim/calls
echo ssh-ed25519 AAAA builder > /root/.ssh/authorized_keys
` + simulatedHostStubs
	if gpu {
		host += "printf '#!/bin/sh\\n' > /sim/bin/nvidia-smi; chmod +x /sim/bin/nvidia-smi; ln -sf /sim/bin/nvidia-ctk /usr/bin/nvidia-ctk\n"
	}
	host += `cp /in/sema-app /in/provision.sh /upload/ 2>/dev/null || { mkdir -p /upload; cp /in/* /upload/; }
status=0; PATH=/sim/bin:$PATH ` + env + ` sh /upload/provision.sh || status=$?
echo "exit=$status"
echo "--- calls"; cat /sim/calls
echo "--- daemon"; cat /etc/docker/daemon.json 2>/dev/null || true
echo "--- agent"; sha256sum /opt/semaphore/sema-app 2>/dev/null || echo none
echo "--- cdi unit"; cat /etc/systemd/system/semaphore-cdi.service 2>/dev/null || echo none
echo "--- left"; ls /root/.ssh/authorized_keys /etc/apt/sources.list.d/nvidia-container-toolkit.list /upload/sema-app 2>&1 || true
`
	out, err := exec.Command("docker", "run", "--rm", "--platform", "linux/amd64", "--network", "none",
		"--label", "semaphore.verification=nebius-image", "-v", dir+":/in:ro",
		"--entrypoint", "sh", WorkerHelperImage, "-c", host).CombinedOutput()
	return string(out), err
}

func TestNebiusWorkerImageOnASimulatedHost(t *testing.T) {
	if os.Getenv("SEMA_TEST_DOCKER") == "" {
		t.Skip("set SEMA_TEST_DOCKER=1 to provision a simulated Nebius host in Docker")
	}
	for _, gpu := range []bool{false, true} {
		out, err := runSimulatedHost(t, gpu, "")
		if err != nil || !strings.Contains(out, "exit=0") {
			t.Fatalf("gpu=%t provisioning failed: %v\n%s", gpu, err, out)
		}
		for _, must := range []string{
			`"userns-remap": "default"`, `"cdi": true`, "systemctl enable docker",
			"docker pull --platform linux/amd64 " + WorkerHelperImage,
			"cloud-init clean --logs",
		} {
			if !strings.Contains(out, must) {
				t.Fatalf("gpu=%t: missing %q\n%s", gpu, must, out)
			}
		}
		// The build host's SSH key, the uploaded binary and the toolkit source are gone.
		for _, gone := range []string{"/root/.ssh/authorized_keys", "/upload/sema-app", "nvidia-container-toolkit.list"} {
			if !regexp.MustCompile(regexp.QuoteMeta(gone) + `'?: No such file`).MatchString(out) {
				t.Fatalf("gpu=%t: build material %s survived\n%s", gpu, gone, out)
			}
		}
		docker := strings.Index(out, "systemctl restart docker")
		pull := strings.Index(out, "docker pull")
		preflight := strings.Index(out, "agent worker-preflight")
		if docker < 0 || pull < docker || preflight < pull {
			t.Fatalf("gpu=%t: daemon, pull and preflight ran out of order\n%s", gpu, out)
		}
		if gpu {
			for _, must := range []string{
				"agent worker-preflight --gpu-profile /upload/gpu.json", "nvidia-ctk runtime configure --runtime=docker",
				"nvidia-container-toolkit=1.17.8-1", "systemctl enable semaphore-cdi.service", "Before=docker.service",
			} {
				if !strings.Contains(out, must) {
					t.Fatalf("gpu image: missing %q\n%s", must, out)
				}
			}
			if strings.Index(out, "nvidia-ctk runtime configure") > docker {
				t.Fatalf("the nvidia runtime was registered after Docker restarted\n%s", out)
			}
		} else if strings.Contains(out, "nvidia") && !strings.Contains(out, "cdi unit\nnone") {
			t.Fatalf("a CPU image installed GPU components\n%s", out)
		}
	}
	// A binary that is not the pinned agent stops the build before anything is installed.
	out, err := runSimulatedHost(t, false, strings.Repeat("0", 64))
	if err != nil || strings.Contains(out, "exit=0") || strings.Contains(out, "apt-get install") {
		t.Fatalf("an unverified agent was installed: %v\n%s", err, out)
	}
}

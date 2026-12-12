package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/semaphoreinf/platform/pkg/appsecret"
	"github.com/semaphoreinf/platform/pkg/appspec"
)

const (
	runtimeSecretPath   = "/run/semaphore/secrets"
	runtimeSecretLabel  = "semaphore.runtime-secrets"
	secretVolumeOptions = "size=1m,mode=0755,nosuid,nodev,noexec,noswap"
	// Platform-owned helper, pinned independently of the workload image.
	secretHelperManifest = "sha256:b95327ce1439e687237841b0210677aeadd62d55a060a5f6bcb9c15bf6251dd3"
	// WorkerHelperImage is the pinned platform image used by dedicated worker probes.
	WorkerHelperImage  = "python@" + secretHelperManifest
	secretHelperConfig = "sha256:b4403f3b7acf5e0700a5dd4e7ab01456d62b557a208a04f8a42d3470d93b5730"
)

var (
	runtimeSecretName = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)
	ownedSecretVolume = regexp.MustCompile(`^(sema-app-[a-f0-9]{32}|sema-a-[a-f0-9]{40})-secrets$`)
)

// The isolated helper verifies the actual filesystem before writing. It never prints input.
const seedSecretFiles = `import base64, json, os, sys
root = "/run/semaphore/secrets"
with open("/proc/self/mountinfo") as mounts:
    if not any(row.split()[4] == root and row.split(" - ", 1)[1].startswith("tmpfs ") for row in mounts):
        sys.exit(1)
if os.listdir(root):
    sys.exit(1)
for name, encoded in json.load(sys.stdin).items():
    if not name or any(ch not in "abcdefghijklmnopqrstuvwxyz0123456789-" for ch in name):
        sys.exit(1)
    fd = os.open(root + "/" + name, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o444)
    with os.fdopen(fd, "wb") as out:
        out.write(base64.b64decode(encoded, validate=True))
`

func dockerContainerID(value string) bool {
	return len(value) == 64 && strings.Trim(value, "0123456789abcdef") == ""
}

func dockerCommandEnvironment() []string {
	env := os.Environ()
	kept := env[:0]
	for _, entry := range env {
		name, _, _ := strings.Cut(entry, "=")
		if name != "SEMA_APP_LOCAL_ORG_SECRET_KEY" {
			kept = append(kept, entry)
		}
	}
	return kept
}

func (r *AppReplica) secretMount(readonly bool) string {
	mount := "type=volume,source=" + r.secretVolume + ",target=" + runtimeSecretPath + ",volume-nocopy"
	if readonly {
		mount += ",readonly"
	}
	return mount
}

func (r *AppReplica) seedRuntimeSecrets(ctx context.Context) error {
	if r.opts.LoadSecrets == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if _, err := r.docker(ctx, "start", r.secretHelper); err != nil {
		return fmt.Errorf("app replica: start secret helper: %w", err)
	}
	values, err := r.opts.LoadSecrets(ctx)
	defer appsecret.ClearRuntimeSecrets(values)
	if err != nil {
		return fmt.Errorf("app replica: load pinned runtime secrets: %w", err)
	}
	if len(values) == 0 || len(values) > 16 {
		return errors.New("app replica: invalid number of pinned runtime secrets")
	}
	files := make(map[string][]byte, len(values))
	for _, value := range values {
		if !runtimeSecretName.MatchString(value.Name) || len(value.Value) == 0 || len(value.Value) > 16<<10 || files[value.Name] != nil {
			return errors.New("app replica: invalid runtime secret file")
		}
		files[value.Name] = value.Value
	}
	payload, err := json.Marshal(files)
	if err != nil {
		return errors.New("app replica: encode runtime secret files")
	}
	defer clear(payload)
	cmd := exec.CommandContext(ctx, r.opts.Docker, "exec", "--interactive", r.secretHelper, "python", "-I", "-B", "-c", seedSecretFiles)
	cmd.Env, cmd.Stdin = dockerCommandEnvironment(), bytes.NewReader(payload)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("app replica: populate runtime secret tmpfs: %w", err)
	}
	return nil
}

func (r *AppReplica) createSecretHelper(ctx context.Context) error {
	r.secretVolume = r.name + "-secrets"
	volume := []string{"volume", "create", "--driver", "local", "--opt", "type=tmpfs", "--opt", "device=tmpfs", "--opt", "o=" + secretVolumeOptions}
	helper := []string{
		"create", "--name", r.name + "-secret-init", "--platform", appspec.ExactImagePlatform,
		"--user", "0:0", "--network", "none", "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"--log-driver", "none", "--mount", r.secretMount(false), "--entrypoint", "python",
	}
	for key, value := range r.opts.Labels {
		volume = append(volume, "--label", key+"="+value)
		helper = append(helper, "--label", key+"="+value)
	}
	owner := runtimeSecretLabel + "=" + r.name
	if _, err := r.docker(ctx, append(volume, "--label", owner, r.secretVolume)...); err != nil {
		return fmt.Errorf("app replica: create runtime secret volume: %w", err)
	}
	out, err := r.docker(ctx, "volume", "inspect", "--format", "{{json .}}", r.secretVolume)
	if err != nil {
		return err
	}
	var info struct {
		Name, Driver    string
		Labels, Options map[string]string
	}
	if json.Unmarshal([]byte(out), &info) != nil || info.Name != r.secretVolume || info.Driver != "local" ||
		info.Labels[runtimeSecretLabel] != r.name || info.Options["type"] != "tmpfs" ||
		info.Options["device"] != "tmpfs" || info.Options["o"] != secretVolumeOptions {
		return errors.New("app replica: runtime secret volume failed tmpfs verification")
	}
	// Remember the unique name before create in case the daemon reply is lost.
	r.secretHelper = r.name + "-secret-init"
	if r.opts.SharedHost {
		helper = append(helper, sharedHelperArgs()...)
	}
	out, err = r.docker(ctx, append(helper, "--label", owner, "python@"+secretHelperManifest,
		"-I", "-B", "-c", "import time; time.sleep(86400)")...)
	if err != nil {
		return fmt.Errorf("app replica: create secret helper: %w", err)
	}
	if id := strings.TrimSpace(out); dockerContainerID(id) {
		r.secretHelper = id
	} else {
		return errors.New("app replica: invalid secret helper create receipt")
	}
	out, err = r.docker(ctx, "inspect", "--type", "container", "--format", "{{.Image}}", r.secretHelper)
	if err != nil {
		return err
	}
	if image := strings.TrimSpace(out); image != secretHelperConfig && image != secretHelperManifest {
		return errors.New("app replica: secret helper image identity mismatch")
	}
	if r.opts.SharedHost {
		if err := r.verifySharedHelper(ctx, r.secretHelper); err != nil {
			return err
		}
	}
	return r.inspectMount(ctx, r.secretHelper, "volume", r.secretVolume, runtimeSecretPath, false)
}

func (r *AppReplica) stopSecretHelper(ctx context.Context) error {
	if r.secretHelper == "" {
		return nil
	}
	if _, err := r.docker(ctx, "stop", "--time", "0", r.secretHelper); err != nil {
		return fmt.Errorf("app replica: stop secret helper: %w", err)
	}
	out, err := r.docker(ctx, "inspect", "--type", "container", "--format", "{{.State.Running}}", r.secretHelper)
	if err != nil {
		return err
	}
	if strings.TrimSpace(out) != "false" {
		return errors.New("app replica: secret helper stop unconfirmed")
	}
	return nil
}

func (r *AppReplica) removeRuntimeSecrets(ctx context.Context) error {
	if r.secretHelper != "" {
		filter := "id=" + r.secretHelper
		if r.secretHelper == r.name+"-secret-init" {
			filter = "name=^/" + r.secretHelper + "$"
		}
		out, err := r.docker(ctx, "ps", "--all", "--no-trunc", "--filter", filter,
			"--filter", "label="+runtimeSecretLabel+"="+r.name, "--format", "{{.ID}}")
		if err != nil {
			return err
		}
		if id := strings.TrimSpace(out); id != "" {
			if !dockerContainerID(id) {
				return errors.New("app replica: ambiguous secret helper cleanup receipt")
			}
			if _, err := r.docker(ctx, "rm", "--force", id); err != nil {
				return err
			}
		}
		r.secretHelper = ""
	}
	if r.secretVolume != "" {
		out, err := r.docker(ctx, "volume", "ls", "--quiet", "--filter", "label="+runtimeSecretLabel+"="+r.name)
		if err != nil {
			return err
		}
		if name := strings.TrimSpace(out); name != "" {
			if name != r.secretVolume {
				return errors.New("app replica: ambiguous runtime secret volume cleanup receipt")
			}
			if _, err := r.docker(ctx, "volume", "rm", name); err != nil {
				return err
			}
		}
		r.secretVolume = ""
	}
	return nil
}

// ReapSecretVolumes runs after the agent has removed its labelled containers.
func ReapSecretVolumes(ctx context.Context, docker, label, value string) error {
	if docker == "" {
		docker = "docker"
	}
	if label == "" || value == "" || strings.ContainsAny(label+value, "=\r\n\x00") {
		return errors.New("reap: invalid secret volume ownership label")
	}
	args := []string{"volume", "ls", "--quiet", "--filter", "label=" + label + "=" + value, "--filter", "label=" + runtimeSecretLabel}
	out, err := runDocker(ctx, docker, args...)
	if err != nil {
		return err
	}
	for _, name := range strings.Fields(out) {
		if !ownedSecretVolume.MatchString(name) {
			return errors.New("reap: ambiguous runtime secret volume listing")
		}
		out, err := runDocker(ctx, docker, "volume", "inspect", "--format", "{{json .Labels}}", name)
		if err != nil {
			return err
		}
		var labels map[string]string
		if json.Unmarshal([]byte(out), &labels) != nil || labels[label] != value || labels[runtimeSecretLabel] != strings.TrimSuffix(name, "-secrets") {
			return errors.New("reap: runtime secret volume ownership not verified")
		}
		if _, err := runDocker(ctx, docker, "volume", "rm", name); err != nil {
			return err
		}
	}
	left, err := runDocker(ctx, docker, args...)
	if err == nil && strings.TrimSpace(left) != "" {
		return errors.New("reap: runtime secret volumes remain")
	}
	return err
}

package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/semaphoreinf/platform/pkg/appsecret"
)

// PullWithAuth pulls one image using credentials written to a fresh 0700 Docker config
// directory that is removed afterwards. The host's default Docker config is never touched.
func PullWithAuth(ctx context.Context, docker, image string, auth appsecret.RegistryAuth) (err error) {
	if err := auth.Validate(); err != nil {
		return err
	}
	if image == "" || strings.ContainsAny(image, " \r\n\x00") {
		return errors.New("pull: invalid image reference")
	}
	if docker == "" {
		docker = "docker"
	}
	dir, err := os.MkdirTemp("", "sema-pull-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	login := base64.StdEncoding.EncodeToString([]byte(auth.Username + ":" + auth.Token))
	config, err := json.Marshal(map[string]any{"auths": map[string]any{auth.Server: map[string]string{"auth": login}}})
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), config, 0o600); err != nil {
		return err
	}
	// Pulls use the replica startup deadline supplied by the caller.
	cmd := exec.CommandContext(ctx, docker, "--config", dir, "pull", "--quiet", image)
	cmd.Env = dockerCommandEnvironment()
	output, err := cmd.CombinedOutput()
	if err != nil {
		if cause := ctx.Err(); cause != nil {
			return fmt.Errorf("pull: private image pull interrupted: %w", cause)
		}
		return privatePullFailure(output)
	}
	return nil
}

// Docker stderr can include registry credentials and signed URLs. Report only
// fixed messages, including when an error cannot be attributed more precisely.
func privatePullFailure(output []byte) error {
	message := strings.ToLower(string(output))
	switch {
	case strings.Contains(message, "no space left on device"), strings.Contains(message, "disk quota exceeded"):
		return errors.New("pull: private image pull exhausted worker disk space")
	case strings.Contains(message, "unauthorized"), strings.Contains(message, "authentication required"),
		strings.Contains(message, "pull access denied"), strings.Contains(message, "403 forbidden"):
		return errors.New("pull: registry refused private image access")
	case strings.Contains(message, "manifest unknown"), strings.Contains(message, "no matching manifest"):
		return errors.New("pull: private image manifest unavailable for worker platform")
	case strings.Contains(message, "tls handshake timeout"), strings.Contains(message, "i/o timeout"),
		strings.Contains(message, "no such host"):
		return errors.New("pull: could not reach the private image registry")
	default:
		return errors.New("pull: private image pull failed")
	}
}

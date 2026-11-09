package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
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
	if _, err := runDocker(ctx, docker, "--config", dir, "pull", image); err != nil {
		// The runtime error may echo registry output; never include credentials in it.
		return errors.New("pull: private image pull failed")
	}
	return nil
}

package agent

import (
	"errors"
	"io"
	"os"
	"regexp"
	"strings"

	"github.com/semaphoreinf/platform/pkg/appsecret"
)

// NebiusMetadataToken is where a Nebius VM with an attached service account finds that account's
// short-lived IAM token, rotated by the platform (docs.nebius.com/cli/compute-vm).
const NebiusMetadataToken = "/mnt/cloud-metadata/token"

var nebiusRegistryHost = regexp.MustCompile(`^cr\.[a-z]{2,}-[a-z]+[0-9]+\.nebius\.cloud$`)

const maxMetadataToken = 64 << 10

// PlacementRegistryAuth returns credentials for pulling image from a placement registry, or
// ok=false when image is not in a registry this source serves.
type PlacementRegistryAuth func(image string) (auth appsecret.RegistryAuth, ok bool, err error)

// NebiusRegistryAuth serves Nebius Container Registry pulls (P22-B4, ADR-112) with the VM's own
// service account token, read at every pull so rotation needs no restart. The worker stores no
// registry key, and no other registry ever receives the token.
func NebiusRegistryAuth(tokenFile string) PlacementRegistryAuth {
	return func(image string) (appsecret.RegistryAuth, bool, error) {
		host, _, found := strings.Cut(image, "/")
		if !found || !nebiusRegistryHost.MatchString(host) {
			return appsecret.RegistryAuth{}, false, nil
		}
		file, err := os.Open(tokenFile)
		if err != nil {
			return appsecret.RegistryAuth{}, true, errors.New("nebius registry: the VM has no service account token")
		}
		defer func() { _ = file.Close() }()
		raw, err := io.ReadAll(io.LimitReader(file, maxMetadataToken+1))
		token := strings.TrimSpace(string(raw))
		if err != nil || len(raw) > maxMetadataToken || token == "" || strings.ContainsAny(token, " \r\n\t") {
			return appsecret.RegistryAuth{}, true, errors.New("nebius registry: invalid service account token")
		}
		return appsecret.RegistryAuth{Server: host, Username: "iam", Token: token}, true, nil
	}
}

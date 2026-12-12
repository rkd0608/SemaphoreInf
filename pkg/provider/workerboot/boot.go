// Package workerboot supplies allocation-bound enrollment for clouds without signed
// instance identity. Verifiers must additionally inspect the provider's VM independently.
package workerboot

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"strings"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

var ID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9-]{0,127}$`)
var path = regexp.MustCompile(`^/[a-zA-Z0-9._/-]{1,255}$`)
var hash = regexp.MustCompile(`^[a-f0-9]{64}$`)

type Config struct {
	ControlURL       string `json:"control_url"`
	AgentPath        string `json:"agent_path"`
	AgentSHA256      string `json:"agent_sha256"`
	GPUProfilePath   string `json:"gpu_profile_path"`
	GPUProfileSHA256 string `json:"gpu_profile_sha256"`
	AppPort          int    `json:"app_port"`
	IngressPort      int    `json:"ingress_port"`
}

func (c Config) Validate() error {
	u, err := url.Parse(c.ControlURL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(c.ControlURL, "'\"\\$`\n\r ") {
		return errors.New("worker bootstrap requires an HTTPS control origin")
	}
	for _, v := range []string{c.AgentPath, c.GPUProfilePath} {
		if !path.MatchString(v) || strings.Contains(v, "..") {
			return errors.New("worker bootstrap requires pinned absolute paths")
		}
	}
	if !hash.MatchString(c.AgentSHA256) || !hash.MatchString(c.GPUProfileSHA256) || c.AppPort < 1 || c.AppPort > 65535 || c.IngressPort < 1 || c.IngressPort > 65535 || c.AppPort == c.IngressPort {
		return errors.New("worker bootstrap requires digests and distinct ports")
	}
	return nil
}

func Credential(key []byte, provider, profile, allocation string) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte("sema-worker-launch-v1\x00" + provider + "\x00" + profile + "\x00" + allocation))
	return hex.EncodeToString(m.Sum(nil))
}
func Prove(credential string, q appdir.WorkerChallenge) string {
	m := hmac.New(sha256.New, []byte(credential))
	m.Write(q.Binding())
	return hex.EncodeToString(m.Sum(nil))
}

// HostCredential is a different authority domain from an allocation launch.
// The host epoch prevents an old boot credential authorizing a replacement.
func HostCredential(key []byte, provider, profile, host string, epoch int64) string {
	m := hmac.New(sha256.New, key)
	fmt.Fprintf(m, "sema-host-launch-v1\x00%s\x00%s\x00%s\x00%d", provider, profile, host, epoch)
	return hex.EncodeToString(m.Sum(nil))
}
func ProveHost(credential string, q appdir.HostChallenge) string {
	m := hmac.New(sha256.New, []byte(credential))
	m.Write(q.Binding())
	return hex.EncodeToString(m.Sum(nil))
}

// Script is host-only. Provider read permission includes this allocation credential, so
// controller/API keys and provider instance-read permissions must never be given to tenants.
// Private workers use the existing outbound link transport, not public app/SSH ingress.
func (c Config) Script(provider, profile, allocation, ref string, key []byte) (string, error) {
	if err := c.Validate(); err != nil {
		return "", err
	}
	if !ID.MatchString(provider) || !ID.MatchString(allocation) || !ID.MatchString(ref) || len(key) != 32 {
		return "", errors.New("invalid worker launch binding")
	}
	return fmt.Sprintf(`#!/bin/sh
set -eu
umask 077
echo '%s  %s' | sha256sum -c - >/dev/null
echo '%s  %s' | sha256sum -c - >/dev/null
install -d -m 0700 /run/semaphore /var/lib/semaphore/artifacts
printf '%%s' '%s' > /run/semaphore/launch-credential
printf '%%s' '%s' > /run/semaphore/provider-ref
SEMA_API_URL='%s' SEMA_CLOUD_LAUNCH_CREDENTIAL_FILE=/run/semaphore/launch-credential SEMA_CLOUD_PROVIDER_REF_FILE=/run/semaphore/provider-ref \
exec '%s' prepared-worker --enroll-self --identity cloud-credential --require-userns-remap --enroll-timeout 6m \
 --allocation '%s' --artifact-root /var/lib/semaphore/artifacts --advertise-host verified --listen-host 0.0.0.0 \
 --worker-path link --gpu-profile '%s' --base-port %d --ingress-port %d
`, c.AgentSHA256, c.AgentPath, c.GPUProfileSHA256, c.GPUProfilePath, Credential(key, provider, profile, allocation), ref, strings.TrimRight(c.ControlURL, "/"), c.AgentPath, allocation, c.GPUProfilePath, c.AppPort, c.IngressPort), nil
}

type Identity struct{ credential, ref string }

func NewIdentity(credentialFile, refFile string) (*Identity, error) {
	read := func(path string) (string, error) {
		f, err := os.Open(path)
		if err != nil {
			return "", err
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 256 {
			return "", errors.New("worker identity file must be private and bounded")
		}
		raw := make([]byte, info.Size())
		if _, err := io.ReadFull(f, raw); err != nil {
			return "", err
		}
		return string(raw), nil
	}
	credential, err := read(credentialFile)
	if err != nil {
		return nil, err
	}
	ref, err := read(refFile)
	if err != nil {
		return nil, err
	}
	if !hash.MatchString(credential) || !ID.MatchString(ref) {
		return nil, errors.New("invalid worker launch credential")
	}
	return &Identity{credential, ref}, nil
}
func (i *Identity) Ref(context.Context) (string, error) { return i.ref, nil }
func (i *Identity) Prove(_ context.Context, q appdir.WorkerChallenge) (string, error) {
	if q.ProviderRef != i.ref {
		return "", errors.New("challenge names another VM")
	}
	return Prove(i.credential, q), nil
}

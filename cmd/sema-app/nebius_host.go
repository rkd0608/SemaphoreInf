package main

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/semaphoreinf/platform/pkg/appapi"
	"github.com/semaphoreinf/platform/pkg/provider/nebiusprov"
)

// Empty configuration leaves host enrollment absent. Invalid explicit input
// refuses API startup before loading provider credentials.
func nebiusHostVerifier(getenv func(string) string) (appapi.HostIdentityVerifier, error) {
	path := getenv("SEMA_HOST_NEBIUS_PROFILE_FILE")
	if path == "" {
		return nil, nil
	}
	var p nebiusprov.RetainedHostProfile
	if err := readNebiusHostProfile(path, &p); err != nil {
		return nil, err
	}
	v, err := newNebiusHostObserver(p, getenv)
	if err != nil {
		return nil, err
	}
	id, _ := p.Identity()
	return appapi.NewHostProfileRegistry(map[string]appapi.HostIdentityVerifier{id: v})
}
func newNebiusHostObserver(p nebiusprov.RetainedHostProfile, getenv func(string) string) (*nebiusprov.HostIdentityVerifier, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	key, err := nebiusLaunchKey(getenv)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	ctx, cancel := context.WithTimeout(context.Background(), nebiusSDKInit)
	defer cancel()
	sdk, err := nebiusprov.NewSDK(ctx, getenv("SEMA_NEBIUS_SERVICE_ACCOUNT_FILE"))
	if err != nil {
		return nil, err
	}
	c, n := sdk.Services().Compute().V1(), sdk.Services().VPC().V1()
	return nebiusprov.NewHostIdentityVerifier(p, c.Instance(), c.Disk(), n.Subnet(), n.SecurityGroup(), n.SecurityRule(), key)
}

func readNebiusHostProfile(path string, p *nebiusprov.RetainedHostProfile) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if st.Size() > 256<<10 {
		return errors.New("host profile exceeds 256 KiB")
	}
	if err := decodeProviderConfig(f, p); err != nil {
		return err
	}
	return p.Validate()
}

func validateNebiusHostConfig(p nebiusprov.RetainedHostProfile, c sharedWorkerConfig) error {
	if err := p.Validate(); err != nil {
		return err
	}
	id, placement := p.Identity()
	m := p.Machine
	safe := regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	if !safe.MatchString(c.Host) || !safe.MatchString(c.Ref) || c.HostEpoch < 1 || c.Profile != id || c.Placement != placement || c.ControlURL != m.ControlURL || c.AgentSHA256 != m.AgentSHA256 || c.GPUProfilePath != m.GPUProfilePath || c.RuntimeProfileSHA256 != m.GPUProfileSHA256 || c.ArtifactRoot != "/var/lib/semaphore/artifacts" || c.StateFile != "/var/lib/semaphore/host/state.json" || c.LaunchCredentialFile != "/var/lib/semaphore/host/launch-credential" || c.Resources.CPUMilli < 1000 || c.Resources.CPUMilli > 1<<40 || c.Resources.MemoryBytes > 1<<60 || c.Resources.MemoryBytes < 512<<20 || c.Resources.DiskBytes < 1<<30 || c.Resources.DiskBytes > m.DiskGiB<<30 || c.BaselineToleranceMiB < 0 || c.BaselineToleranceMiB > 1024 || c.MaxIdleMemoryMiB < 0 || c.MaxIdleMemoryMiB > 1024 {
		return errors.New("bootstrap differs from frozen host profile or private runtime paths")
	}
	return nil
}

func renderNebiusHostBootstrap(p nebiusprov.RetainedHostProfile, c sharedWorkerConfig, key []byte) (string, error) {
	if err := validateNebiusHostConfig(p, c); err != nil {
		return "", err
	}
	if len(key) != 32 {
		return "", errors.New("32-byte launch key required")
	}
	m := p.Machine
	raw, _ := json.Marshal(c)
	credential := nebiusprov.HostLaunchCredential(key, c.Host)
	defer clear(credential)
	unit := fmt.Sprintf("[Unit]\nDescription=Semafore retained host\nAfter=network-online.target docker.service\nWants=network-online.target\nRequires=docker.service\n[Service]\nType=simple\nUMask=0077\nExecStart=%s shared-worker --config /var/lib/semaphore/host/config.json\nRestart=on-failure\nRestartSec=5\n[Install]\nWantedBy=multi-user.target\n", m.AgentPath)
	var out strings.Builder
	out.WriteString("#cloud-config\nwrite_files:\n")
	for _, f := range []struct{ path, body string }{{"/var/lib/semaphore/host/config.json", string(raw)}, {c.LaunchCredentialFile, hex.EncodeToString(credential)}, {"/etc/systemd/system/sema-host.service", unit}} {
		fmt.Fprintf(&out, "  - path: %s\n    owner: root:root\n    permissions: '0600'\n    encoding: b64\n    content: %s\n", f.path, base64.StdEncoding.EncodeToString([]byte(f.body)))
	}
	fmt.Fprintf(&out, "runcmd:\n  - [/bin/sh, -ec, \"chmod 0700 /var/lib/semaphore/host; echo '%s  %s' | sha256sum -c - >/dev/null; systemctl daemon-reload; systemctl enable --now sema-host.service\"]\n", m.AgentSHA256, m.AgentPath)
	return out.String(), nil
}

// This command performs no SDK/provider calls. It writes a private bootstrap for
// an already reviewed VM and prints the nonsecret launch-config digest only.
func runNebiusHostBootstrap(args []string) error {
	flags := flag.NewFlagSet("nebius-host-bootstrap", flag.ContinueOnError)
	profile := flags.String("profile", "", "reviewed retained-host profile JSON")
	config := flags.String("config", "", "private shared-worker JSON with provider-assigned ref")
	output := flags.String("output", "", "new private cloud-config file outside the checkout")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *profile == "" || *config == "" || !filepath.IsAbs(*output) {
		return errors.New("profile, config and absolute output are required")
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(*output))
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(cwd, filepath.Join(parent, filepath.Base(*output)))
	if err != nil || rel == "." || (!strings.HasPrefix(rel, ".."+string(os.PathSeparator)) && rel != "..") {
		return errors.New("credential-bearing bootstrap must be outside the checkout")
	}
	var p nebiusprov.RetainedHostProfile
	if err := readNebiusHostProfile(*profile, &p); err != nil {
		return err
	}
	var c sharedWorkerConfig
	if err := privateJSON(*config, &c); err != nil {
		return err
	}
	key, err := nebiusLaunchKey(os.Getenv)
	if err != nil {
		return err
	}
	defer clear(key)
	data, err := renderNebiusHostBootstrap(p, c, key)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(*output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, writeErr := f.WriteString(data)
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	_, err = fmt.Fprintln(os.Stdout, c.digest())
	return err
}

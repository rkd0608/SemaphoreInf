package nebiusprov

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"time"

	compute "github.com/nebius/gosdk/proto/nebius/compute/v1"
	computesdk "github.com/nebius/gosdk/services/nebius/compute/v1"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// Nebius has no signed instance identity document, so enrollment uses an allocation-bound
// launch credential (ADR-100, ADR-104): the controller derives it from the launch key and the
// allocation ID and hands it to the VM in its boot script; the worker proves the challenge with
// it; the API's verifier derives the same credential, checks the proof, then inspects the VM
// independently through the Nebius API and takes the route from what Nebius reports.

const credentialPurpose = "semaphore-nebius-launch-credential-v1|"

// LaunchCredential is the allocation's secret, derived so the API needs no stored copy.
func LaunchCredential(launchKey []byte, allocation string) string {
	mac := hmac.New(sha256.New, launchKey)
	mac.Write([]byte(credentialPurpose + allocation))
	return hex.EncodeToString(mac.Sum(nil))
}

// ProveChallenge binds the launch credential to one challenge.
func ProveChallenge(credential string, q appdir.WorkerChallenge) string {
	mac := hmac.New(sha256.New, []byte(credential))
	mac.Write(q.Binding())
	return hex.EncodeToString(mac.Sum(nil))
}

// UserData renders cloud-config for the boot script. It carries the launch credential, readable by
// the VM and by holders of instance-read permission in the platform's project; the credential
// proves only this allocation, and enrollment rechecks the VM through the Nebius API.
func (l *Launcher) UserData(allocation string) (string, error) {
	if !safeID.MatchString(allocation) {
		return "", errors.New("invalid allocation ID")
	}
	p := l.profile
	control := strings.TrimRight(p.ControlURL, "/")
	ice := ""
	if p.ICEUDPPort != 0 {
		ice = fmt.Sprintf(" --ice-udp-port %d", p.ICEUDPPort)
	}
	serving := ""
	if p.Private || p.WorkerPath != "" {
		if err := p.Validate(); err != nil {
			return "", err
		}
	}
	switch p.ServingCheck {
	case "":
	case appdir.ServingCheckDirectory, appdir.ServingCheckLocal:
		serving = fmt.Sprintf(" --serving-check %s", p.ServingCheck)
	default:
		return "", errors.New("invalid serving check")
	}
	if p.WorkerPath != "" {
		serving += " --worker-path " + p.WorkerPath
	}
	gpuCheck, gpuArgs := "", ""
	if p.GPU.Count > 0 {
		if err := p.Validate(); err != nil {
			return "", err
		}
		gpuCheck = fmt.Sprintf("echo '%s  %s' | sha256sum -c - >/dev/null\n", p.GPUProfileSHA256, p.GPUProfilePath)
		gpuArgs = fmt.Sprintf(" --gpu-profile '%s'", p.GPUProfilePath)
	}
	script := fmt.Sprintf(`#!/bin/sh
# SemaphoreInf prepared worker bootstrap (Nebius).
set -eu
umask 077
echo 'semaphore worker bootstrap: started'
trap 'rc=$?; if [ "$rc" -ne 0 ]; then echo "semaphore worker bootstrap: failed ($rc)" >&2; fi' 0
rm -f -- "$0"
%s
echo '%s  '"$agent" | sha256sum -c - >/dev/null
%sinstall -d -m 0700 /var/lib/semaphore/artifacts /run/semaphore
printf '%%s' '%s' > /run/semaphore/launch-credential
SEMA_API_URL='%s' SEMA_NEBIUS_LAUNCH_CREDENTIAL_FILE=/run/semaphore/launch-credential \
  exec "$agent" prepared-worker --enroll-self --identity nebius --require-userns-remap \
  --enroll-timeout 6m \
  --allocation '%s' --artifact-root /var/lib/semaphore/artifacts \
  --advertise-host verified --listen-host 0.0.0.0 --base-port %d --ingress-port %d%s%s%s
`, agentFetch(p), p.AgentSHA256, gpuCheck, LaunchCredential(l.launchKey, allocation), control, allocation, p.AppPort, p.IngressPort, ice, gpuArgs, serving)
	// Pass the private runtime file to the shell. The VM can mount /run noexec.
	const path = "/run/semaphore/worker-bootstrap"
	return "#cloud-config\nwrite_files:\n  - path: " + path + "\n" +
		"    owner: root:root\n    permissions: '0600'\n    content: |\n      " +
		strings.ReplaceAll(strings.TrimSuffix(script, "\n"), "\n", "\n      ") +
		"\nruncmd:\n  - [/bin/sh, " + path + "]\n", nil
}

// agentFetch selects the agent: the image's baked binary, or a release downloaded at boot and
// verified against the profile's SHA-256 before it runs.
func agentFetch(p Profile) string {
	if p.AgentURL == "" {
		return fmt.Sprintf("agent='%s'", p.AgentPath)
	}
	return fmt.Sprintf(`agent=/var/lib/semaphore/sema-agent
install -d -m 0700 /var/lib/semaphore
curl -fsS --retry 8 --retry-all-errors --connect-timeout 10 --max-time 600 -o "$agent.download" '%s'
echo '%s  '"$agent.download" | sha256sum -c - >/dev/null
chmod 0755 "$agent.download"
mv -f "$agent.download" "$agent"
echo 'semaphore worker bootstrap: agent downloaded'`, p.AgentURL, p.AgentSHA256)
}

// IdentityVerifier checks a worker's proof and inspects its VM independently.
type IdentityVerifier struct {
	profile   Profile
	instances computesdk.InstanceService
	launchKey []byte
}

// NewIdentityVerifier uses read access to the project's VMs and the shared launch key.
func NewIdentityVerifier(profile Profile, instances computesdk.InstanceService, launchKey []byte) (*IdentityVerifier, error) {
	if err := profile.Validate(); err != nil {
		return nil, err
	}
	if instances == nil || len(launchKey) < 32 {
		return nil, errors.New("nebius verifier requires the Compute instance service and a 32-byte launch key")
	}
	return &IdentityVerifier{profile: profile, instances: instances, launchKey: append([]byte(nil), launchKey...)}, nil
}

// VerifyWorker accepts a proof only for the allocation's own running VM, launched from this
// profile, and returns the public route Nebius reports for it.
func (v *IdentityVerifier) VerifyWorker(ctx context.Context, q appdir.WorkerChallenge, proof string) (appdir.WorkerRoute, error) {
	if !nebiusID.MatchString(q.ProviderRef) || !safeID.MatchString(q.Allocation) || !time.Now().Before(q.ExpiresAt) {
		return appdir.WorkerRoute{}, errors.New("invalid Nebius allocation or expired challenge")
	}
	if q.ProfileID != "" && q.ProfileID != v.profile.id() {
		return appdir.WorkerRoute{}, errors.New("worker allocation does not match the registered Nebius profile")
	}
	want := ProveChallenge(LaunchCredential(v.launchKey, q.Allocation), q)
	if len(proof) != len(want) || !hmac.Equal([]byte(proof), []byte(want)) {
		return appdir.WorkerRoute{}, errors.New("worker proof does not match the allocation's launch credential")
	}
	i, err := v.instances.Get(ctx, &compute.GetInstanceRequest{Id: q.ProviderRef})
	if err != nil {
		return appdir.WorkerRoute{}, fmt.Errorf("nebius inspect worker: %w", err)
	}
	host, err := v.check(i, q)
	if err != nil {
		return appdir.WorkerRoute{}, err
	}
	return appdir.WorkerRoute{Host: host, IngressPort: v.profile.IngressPort, ICEUDPPort: v.profile.ICEUDPPort, Public: !v.profile.Private}, nil
}

func (v *IdentityVerifier) check(i *compute.Instance, q appdir.WorkerChallenge) (string, error) {
	p, md, spec := v.profile, i.GetMetadata(), i.GetSpec()
	if md.GetId() != q.ProviderRef || md.GetParentId() != p.Project || md.GetName() != q.Allocation ||
		md.GetLabels()[allocationLabel] != q.Allocation {
		return "", errors.New("the VM is not the allocation's worker")
	}
	if i.GetStatus().GetState() != compute.InstanceStatus_RUNNING {
		return "", errors.New("the worker VM is not running")
	}
	res := spec.GetResources()
	if res.GetPlatform() != p.Platform || res.GetPreset() != p.Preset || spec.GetServiceAccountId() != p.ServiceAccountID {
		return "", errors.New("the worker VM does not match the launch profile")
	}
	nics := spec.GetNetworkInterfaces()
	if len(nics) != 1 || nics[0].GetSubnetId() != p.Subnet || len(nics[0].GetSecurityGroups()) != 1 ||
		nics[0].GetSecurityGroups()[0].GetId() != p.SecurityGroup {
		return "", errors.New("the worker VM network does not match the launch profile")
	}
	statuses := i.GetStatus().GetNetworkInterfaces()
	if len(statuses) != 1 {
		return "", errors.New("the worker VM reports no single network interface")
	}
	if p.Private {
		if nics[0].GetPublicIpAddress() != nil || statuses[0].GetPublicIpAddress().GetAddress() != "" {
			return "", errors.New("private worker unexpectedly has a public address")
		}
		host, err := hostOf(statuses[0].GetIpAddress().GetAddress())
		if err != nil {
			return "", errors.New("private worker has no usable private address")
		}
		addr, err := netip.ParseAddr(host)
		if err != nil || !addr.IsPrivate() {
			return "", errors.New("private worker address is not private")
		}
		return host, nil
	}
	host, err := hostOf(statuses[0].GetPublicIpAddress().GetAddress())
	if err != nil {
		return "", errors.New("the worker VM has no usable public address")
	}
	return host, nil
}

// hostOf accepts an address or a single-address prefix as Nebius reports it.
func hostOf(raw string) (string, error) {
	if prefix, err := netip.ParsePrefix(raw); err == nil {
		if !prefix.IsSingleIP() {
			return "", errors.New("not a single address")
		}
		return prefix.Addr().String(), nil
	}
	addr, err := netip.ParseAddr(raw)
	if err != nil {
		return "", err
	}
	return addr.String(), nil
}

// metadataURL is the Nebius instance metadata service, reachable only from the VM.
const metadataURL = "http://metadata.nebius.internal/v1/instance-data/id"

// InstanceIdentity is the worker half: its VM ID from the metadata service and proofs from its
// launch credential file.
type InstanceIdentity struct {
	credentialFile string
	http           *http.Client
	metadata       string
}

// NewInstanceIdentity reads the credential file path the boot script exported.
func NewInstanceIdentity(credentialFile string) (*InstanceIdentity, error) {
	if credentialFile == "" {
		return nil, errors.New("SEMA_NEBIUS_LAUNCH_CREDENTIAL_FILE is required for the nebius identity")
	}
	return &InstanceIdentity{credentialFile: credentialFile, http: &http.Client{Timeout: 5 * time.Second}, metadata: metadataURL}, nil
}

// Ref is the VM's own ID.
func (w *InstanceIdentity) Ref(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, w.metadata, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Metadata", "true")
	resp, err := w.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("nebius metadata: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 256))
	id := strings.TrimSpace(strings.Trim(strings.TrimSpace(string(raw)), `"`))
	if err != nil || resp.StatusCode != http.StatusOK || !nebiusID.MatchString(id) {
		return "", errors.New("nebius metadata returned no instance ID")
	}
	return id, nil
}

// Prove signs a challenge for this VM only.
func (w *InstanceIdentity) Prove(ctx context.Context, q appdir.WorkerChallenge) (string, error) {
	ref, err := w.Ref(ctx)
	if err != nil {
		return "", err
	}
	if q.ProviderRef != ref {
		return "", errors.New("worker challenge names another provider resource")
	}
	raw, err := os.ReadFile(w.credentialFile)
	credential := strings.TrimSpace(string(raw))
	if err != nil || !digestHex.MatchString(credential) {
		return "", errors.New("the launch credential file is missing or malformed")
	}
	return ProveChallenge(credential, q), nil
}

func (v *IdentityVerifier) LaunchProfile() (string, string) {
	return v.profile.id(), v.profile.placement()
}

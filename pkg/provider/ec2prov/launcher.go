package ec2prov

import (
	"context"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/signer/v4"

	"github.com/semaphoreinf/platform/pkg/agent"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/provider/scratch"
)

// The EC2 launcher creates one private, dedicated worker VM per prepared allocation. It uses
// the pinned launch profile the identity verifier later checks, an idempotent client token,
// and credential-free user data that only starts the pinned trusted agent.

const (
	ec2APIVersion    = "2016-11-15"
	allocationTagKey = "semaphore:allocation"
	clusterTagKey    = "semaphore:cluster"
)

var (
	safeID           = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,64}$`)
	sha256Hex        = regexp.MustCompile(`^[a-f0-9]{64}$`)
	agentPath        = regexp.MustCompile(`^/[a-zA-Z0-9._/-]{1,200}$`)
	createRejections = map[string]appdir.ProviderCreateFailure{
		// The request was rejected before any instance could exist.
		"InsufficientInstanceCapacity": appdir.ProviderCapacityUnavailable,
		"InstanceLimitExceeded":        appdir.ProviderQuotaExceeded,
		"VcpuLimitExceeded":            appdir.ProviderQuotaExceeded,
		"Unsupported":                  appdir.ProviderInvalidProfile,
		"InvalidParameterValue":        appdir.ProviderInvalidProfile,
		"InvalidParameterCombination":  appdir.ProviderInvalidProfile,
		"InvalidAMIID.NotFound":        appdir.ProviderInvalidProfile,
		"InvalidSubnetID.NotFound":     appdir.ProviderInvalidProfile,
		"InvalidGroup.NotFound":        appdir.ProviderInvalidProfile,
		"MissingParameter":             appdir.ProviderInvalidProfile,
		"UnauthorizedOperation":        appdir.ProviderCreateRejected,
	}
)

// LaunchProfile extends the verified worker profile with the bootstrap inputs.
type LaunchProfile struct {
	Profile
	GPU     appspec.GPU             `json:"gpu"`
	Billing *appdir.ProviderBilling `json:"billing,omitempty"`
	// ControlURL is the HTTPS control-plane API the worker enrolls with.
	ControlURL string `json:"control_url"`
	// AgentPath and AgentSHA256 pin the trusted agent binary baked into the AMI.
	AgentPath   string `json:"agent_path"`
	AgentSHA256 string `json:"agent_sha256"`
	// AgentURL selects a digest-verified agent download on CPU workers.
	// PreparedRuntime pins a private runtime-only AMI with Docker and the helper.
	PreparedRuntime  bool   `json:"prepared_runtime,omitempty"`
	AgentURL         string `json:"agent_url,omitempty"`
	GPUProfilePath   string `json:"gpu_profile_path,omitempty"`
	GPUProfileSHA256 string `json:"gpu_profile_sha256,omitempty"`
	AppPort          int    `json:"app_port"`
	IngressPort      int    `json:"ingress_port"`
	// ICEUDPPort, when nonzero, is the worker UDP port published for a WebRTC app ICE. The
	// worker security group admits it only from the media relay.
	ICEUDPPort int `json:"ice_udp_port,omitempty"`
	// DetailedMonitoring reports the worker's CloudWatch metrics every minute instead of every
	// five (a small per-instance charge); staging turns it on to observe short runs.
	DetailedMonitoring bool `json:"detailed_monitoring,omitempty"`
	// RootVolume tunes the gp3 root volume (storage.go). A profile that declares neither it nor
	// Scratch keeps the AMI's own root volume, so live profiles launch exactly as before.
	RootVolume RootVolume `json:"root_volume,omitzero"`
	// Scratch is the scratch-tier capability (ADR-153): local_nvme_gib declares the instance
	// type's NVMe instance store; min_gib and max_gib bound the root volume.
	Scratch scratch.Config `json:"scratch,omitzero"`
}

// Validate checks offline launch inputs before any credentials are loaded.
func (p LaunchProfile) Validate() error {
	if err := p.validate(); err != nil {
		return err
	}
	if err := p.GPU.Validate(); err != nil {
		return err
	}
	if p.GPU.Count > 0 && (!agentPath.MatchString(p.GPUProfilePath) || strings.Contains(p.GPUProfilePath, "..") || !sha256Hex.MatchString(p.GPUProfileSHA256)) {
		return errors.New("EC2 GPU launcher requires a pinned GPU runtime profile path and SHA-256")
	}
	if p.GPU.Count == 0 && (p.GPUProfilePath != "" || p.GPUProfileSHA256 != "") {
		return errors.New("EC2 CPU launcher must not declare a GPU runtime profile")
	}
	if p.Billing != nil {
		if err := p.Billing.Validate(); err != nil {
			return err
		}
	}
	u, err := url.Parse(p.ControlURL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" ||
		strings.ContainsAny(p.ControlURL, "'\"\\$`\n\r ") {
		return errors.New("EC2 launcher requires an HTTPS control URL")
	}
	if !agentPath.MatchString(p.AgentPath) || strings.Contains(p.AgentPath, "..") || !sha256Hex.MatchString(p.AgentSHA256) {
		return errors.New("EC2 launcher requires a pinned trusted agent path and SHA-256")
	}
	if p.PreparedRuntime && p.AgentURL == "" {
		return errors.New("prepared CPU runtime requires a pinned agent download")
	}
	if p.AgentURL != "" && !plainHTTPS(p.AgentURL) {
		return errors.New("EC2 launcher agent_url must be a plain https URL")
	}
	if p.AgentURL != "" && p.GPU.Count > 0 {
		return errors.New("EC2 GPU workers need their prepared image; agent_url is for CPU workers")
	}
	if p.AppPort < 1 || p.AppPort > 65535 || p.IngressPort < 1 || p.IngressPort > 65535 || p.AppPort == p.IngressPort {
		return errors.New("EC2 launcher requires distinct app and ingress ports")
	}
	if p.ICEUDPPort < 0 || p.ICEUDPPort > 65535 || (p.ICEUDPPort != 0 && (p.ICEUDPPort == p.AppPort || p.ICEUDPPort == p.IngressPort)) {
		return errors.New("EC2 launcher ICE UDP port must be 1-65535 and distinct from the app and ingress ports")
	}
	for _, v := range []string{p.Image, p.InstanceType, p.Subnet, p.SecurityGroup} {
		if !safeID.MatchString(v) {
			return errors.New("EC2 launcher profile identifiers are invalid")
		}
	}
	return p.validateStorage()
}

// Launcher implements appdir.PreparedRevisionProvider for EC2, with complete paged listings,
// direct inspection and a recorded launch profile for reconciliation.
var (
	_ appdir.PreparedRevisionProvider = (*Launcher)(nil)
	_ appdir.PagedLister              = (*Launcher)(nil)
	_ appdir.Inspector                = (*Launcher)(nil)
	_ appdir.ProfiledProvider         = (*Launcher)(nil)
	_ appdir.ChildInventory           = (*Launcher)(nil)
	_ appdir.PreparedPlacementChecker = (*Launcher)(nil)
)

type Launcher struct {
	profile     LaunchProfile
	credentials aws.CredentialsProvider
	http        *http.Client
}

// NewLauncher takes process-only launcher credentials, separate from the identity observer's.
func NewLauncher(profile LaunchProfile, credentials aws.CredentialsProvider) (*Launcher, error) {
	return NewLauncherWithTransport(profile, credentials, nil)
}

// NewLauncherWithTransport uses an operator-provided transport (for example an egress proxy or
// a simulated endpoint); nil uses the default. Redirects are never followed.
func NewLauncherWithTransport(profile LaunchProfile, credentials aws.CredentialsProvider, transport http.RoundTripper) (*Launcher, error) {
	if credentials == nil {
		return nil, errors.New("EC2 launcher requires process credentials")
	}
	if err := profile.Validate(); err != nil {
		return nil, err
	}
	if profile.Billing != nil {
		billing := *profile.Billing
		profile.Billing = &billing
	}
	return &Launcher{profile: profile, credentials: credentials, http: &http.Client{
		Transport: transport, Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

// UserData renders the boot script. It holds identifiers and the pinned agent digest only:
// no credential, token or secret. The worker enrolls itself (ADR-091): it claims its challenge
// from the private API with its instance-role proof, so no operator or relay is involved.
//
// With local NVMe declared in the profile, the script mounts the instance store as the
// artifact root; CreatePreparedRevision decides per revision (StoragePlan).
func (l *Launcher) UserData(allocation string) (string, error) {
	return l.userData(allocation, l.profile.Scratch.LocalNVMeGiB > 0)
}

func (l *Launcher) userData(allocation string, localScratch bool) (string, error) {
	if !safeID.MatchString(allocation) {
		return "", errors.New("invalid allocation ID")
	}
	p := l.profile
	if err := p.Validate(); err != nil {
		return "", err
	}
	control := strings.TrimRight(p.ControlURL, "/")
	gpuCheck, gpuArgs := "", ""
	if p.GPU.Count > 0 {
		gpuCheck = fmt.Sprintf("echo '%s  %s' | sha256sum -c - >/dev/null\n", p.GPUProfileSHA256, p.GPUProfilePath)
		gpuArgs = fmt.Sprintf(" --gpu-profile '%s'", p.GPUProfilePath)
	}
	artifactRoot := "install -d -m 0700 /var/lib/semaphore/artifacts\n"
	if localScratch {
		artifactRoot = instanceStoreSetup
	}
	return fmt.Sprintf(`#!/bin/sh
# SemaphoreInf prepared worker bootstrap. Contains no credentials.
set -eu
umask 077
%s
echo '%s  '"$agent" | sha256sum -c - >/dev/null
%s%stoken=$(curl -sf -X PUT -H 'X-aws-ec2-metadata-token-ttl-seconds: 60' http://169.254.169.254/latest/api/token)
address=$(curl -sf -H "X-aws-ec2-metadata-token: $token" http://169.254.169.254/latest/meta-data/local-ipv4)
SEMA_API_URL='%s' exec "$agent" prepared-worker --enroll-self --identity ec2 --require-userns-remap \
  --allocation '%s' --artifact-root /var/lib/semaphore/artifacts \
  --advertise-host "$address" --base-port %d --ingress-port %d%s%s
`, agentSetup(p), p.AgentSHA256, gpuCheck, artifactRoot, control, allocation, p.AppPort, p.IngressPort, iceFlag(p.ICEUDPPort), gpuArgs), nil
}

// agentSetup selects the agent. With no AgentURL it is the binary baked into the prepared
// image. With one, the release is downloaded in the background while the stock image is
// prepared, exactly as infra/worker-ami/provision.sh prepares a CPU image (Docker with user
// namespace remapping and no-new-privileges, set before the daemon first starts, with pigz and
// six parallel layer downloads), unless the optional CPU runtime image already carries it. The
// release digest stays independent of that choice.
func agentSetup(p LaunchProfile) string {
	if p.AgentURL == "" {
		return fmt.Sprintf("agent='%s'", p.AgentPath)
	}
	installRuntime := `dnf -y -q --setopt=tsflags=nodocs --disableplugin=generate_completion_cache install docker pigz
install -d -m 0755 /etc/docker
printf '%s\n' '{"userns-remap":"default","no-new-privileges":true,"max-concurrent-downloads":6}' > /etc/docker/daemon.json`
	if p.PreparedRuntime {
		installRuntime = `test -f /opt/semaphore/runtime-v1`
	}
	return fmt.Sprintf(`agent=/var/lib/semaphore/sema-agent
install -d -m 0700 /var/lib/semaphore
curl -fsS --retry 8 --retry-all-errors --connect-timeout 10 --max-time 600 -o "$agent.download" '%s' &
download=$!
trap 'kill "$download" 2>/dev/null || true' EXIT
umask 022
%s
systemctl enable --now docker
# The runtime isolation probe deliberately uses --pull=never.
if ! docker image inspect '%s' >/dev/null 2>&1; then
for delay in 1 2 4 8; do
  docker pull --platform %s '%s' && break
  [ "$delay" -lt 8 ] || exit 1
  sleep "$delay"
done
fi
umask 077
wait "$download"
trap - EXIT
echo '%s  '"$agent.download" | sha256sum -c - >/dev/null
chmod 0755 "$agent.download"
mv -f "$agent.download" "$agent"`, p.AgentURL, installRuntime, agent.WorkerHelperImage, appspec.ExactImagePlatform, agent.WorkerHelperImage, p.AgentSHA256)
}

// plainHTTPS accepts an https URL with a host and nothing a shell could interpret.
func plainHTTPS(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil && u.RawQuery == "" &&
		u.Fragment == "" && !strings.ContainsAny(raw, "'\"\\$`\n\r ")
}

func iceFlag(port int) string {
	if port == 0 {
		return ""
	}
	return fmt.Sprintf(" --ice-udp-port %d", port)
}

func (l *Launcher) Create(context.Context, appdir.CreateRequest) (appdir.CreateResult, error) {
	return appdir.CreateResult{}, fmt.Errorf("%w: the EC2 launcher runs prepared organization revisions only", appdir.ProviderInvalidProfile)
}

func (l *Launcher) PreparedWorkerCapabilities() appdir.PreparedWorkerCapabilities {
	caps := appdir.PreparedWorkerCapabilities{
		VMIsolation: true, PrivateNetwork: true, InstanceIdentity: true, CustomImages: true,
		UDPIngress: l.profile.ICEUDPPort != 0,
	}
	if l.profile.Billing != nil {
		caps.Billing = *l.profile.Billing
	}
	return caps
}

// ProviderName is the platform's name for this provider (ADR-104).
func (l *Launcher) ProviderName() string { return "aws" }

// ProfileGPU is the accelerator every instance of the profile provides.
func (l *Launcher) ProfileGPU() appspec.GPU { return l.profile.GPU }

// CheckPreparedPlacement narrows the shared checks to this profile's accelerator: the
// revision must match it exactly, so a GPU revision is admitted only on the GPU profile that
// provides that type and count, and a CPU profile still refuses every GPU revision (R7).
func (l *Launcher) CheckPreparedPlacement(spec appspec.Spec) error {
	if !spec.AllowsGPU(l.profile.GPU) {
		return fmt.Errorf("%w: EC2 GPU type and count must match the selected profile", appdir.ErrPlacementUnavailable)
	}
	return nil
}

// CreatePreparedRevision launches one instance. The allocation ID is the client token, so a
// retried or ambiguous call can never create a second instance for the same allocation.
func (l *Launcher) CreatePreparedRevision(ctx context.Context, req appdir.CreateRequest) (appdir.CreateResult, error) {
	if req.Organization == "" || req.Revision == "" || req.ResolvedImage == nil ||
		req.AgentToken != "" || !safeID.MatchString(req.AllocationID) || !safeID.MatchString(req.Cluster) {
		return appdir.CreateResult{}, fmt.Errorf("%w: not an exact prepared revision request", appdir.ProviderInvalidProfile)
	}
	spec, err := appspec.Parse(req.Spec)
	if err != nil {
		return appdir.CreateResult{}, fmt.Errorf("%w: invalid prepared app spec", appdir.ProviderInvalidProfile)
	}
	if (spec.Artifacts == nil) != (req.ArtifactSHA256 == "") {
		return appdir.CreateResult{}, fmt.Errorf("%w: artifact identity does not match prepared spec", appdir.ProviderInvalidProfile)
	}
	if err := appdir.CheckPreparedPlacement(l, spec); err != nil {
		return appdir.CreateResult{}, fmt.Errorf("%w: %w", appdir.ProviderInvalidProfile, err)
	}
	if req.CacheVolume != nil && !l.PreparedWorkerCapabilities().CacheVolumes {
		return appdir.CreateResult{}, fmt.Errorf("%w: %w: organization cache volumes are unavailable", appdir.ProviderInvalidProfile, appdir.ErrPlacementUnavailable)
	}
	storage, err := l.profile.StoragePlan(spec)
	if err != nil {
		return appdir.CreateResult{}, fmt.Errorf("%w: %w", appdir.ProviderInvalidProfile, err)
	}
	logStoragePlan(ctx, req.AllocationID, storage)
	script, err := l.userData(req.AllocationID, storage.LocalScratch())
	if err != nil {
		return appdir.CreateResult{}, fmt.Errorf("%w: %w", appdir.ProviderInvalidProfile, err)
	}
	p := l.profile
	form := url.Values{
		"Action": {"RunInstances"}, "Version": {ec2APIVersion},
		"ImageId": {p.Image}, "InstanceType": {p.InstanceType}, "MinCount": {"1"}, "MaxCount": {"1"},
		"ClientToken":                                 {req.AllocationID},
		"IamInstanceProfile.Arn":                      {p.InstanceProfile},
		"InstanceInitiatedShutdownBehavior":           {"terminate"},
		"MetadataOptions.HttpTokens":                  {"required"},
		"MetadataOptions.HttpPutResponseHopLimit":     {"1"},
		"MetadataOptions.HttpEndpoint":                {"enabled"},
		"NetworkInterface.1.DeviceIndex":              {"0"},
		"NetworkInterface.1.SubnetId":                 {p.Subnet},
		"NetworkInterface.1.SecurityGroupId.1":        {p.SecurityGroup},
		"NetworkInterface.1.AssociatePublicIpAddress": {"false"},
		"NetworkInterface.1.DeleteOnTermination":      {"true"},
		"TagSpecification.1.ResourceType":             {"instance"},
		"TagSpecification.1.Tag.1.Key":                {allocationTagKey},
		"TagSpecification.1.Tag.1.Value":              {req.AllocationID},
		"TagSpecification.1.Tag.2.Key":                {clusterTagKey},
		"TagSpecification.1.Tag.2.Value":              {req.Cluster},
		"UserData":                                    {base64.StdEncoding.EncodeToString([]byte(script))},
	}
	if p.AvailabilityZone != "" {
		form.Set("Placement.AvailabilityZone", p.AvailabilityZone)
	}
	if p.DetailedMonitoring {
		form.Set("Monitoring.Enabled", "true")
	}
	if p.DeclaresStorage() {
		p.setBlockDeviceMapping(form, storage)
	}
	// The root volume and network interface carry the same tags, so reconciliation can find
	// any child that outlives the instance before it releases quota.
	for i, kind := range []string{"volume", "network-interface"} {
		prefix := "TagSpecification." + strconv.Itoa(i+2) + "."
		form.Set(prefix+"ResourceType", kind)
		form.Set(prefix+"Tag.1.Key", allocationTagKey)
		form.Set(prefix+"Tag.1.Value", req.AllocationID)
		form.Set(prefix+"Tag.2.Key", clusterTagKey)
		form.Set(prefix+"Tag.2.Value", req.Cluster)
	}
	var out struct {
		Instances []struct {
			ID string `xml:"instanceId"`
		} `xml:"instancesSet>item"`
	}
	if err := l.call(ctx, form, &out); err != nil {
		return appdir.CreateResult{}, err
	}
	if len(out.Instances) != 1 || !instanceID.MatchString(out.Instances[0].ID) {
		return appdir.CreateResult{}, errors.New("EC2 create returned no unique instance; reconcile by tag")
	}
	return appdir.CreateResult{Ref: out.Instances[0].ID}, nil
}

// listPageSize bounds one DescribeInstances page; the allocator follows every NextToken.
const listPageSize = "200"

// maxListPages bounds a full listing so a provider that never finishes yields an error.
const maxListPages = 10000

// LaunchProfile identifies the pinned launch profile and placement every instance uses. The
// allocator records both with each intent and adopts only instances observed with this profile.
func (l *Launcher) LaunchProfile() (string, string) {
	p := l.profile
	return profileID(p.Image, p.InstanceType, p.Subnet, p.SecurityGroup, p.InstanceProfile), p.Account + "/" + p.Region + "/" + p.Subnet
}

func profileID(image, instanceType, subnet, groups, instanceProfile string) string {
	return "ec2:" + strings.Join([]string{image, instanceType, subnet, groups, instanceProfile}, "|")
}

// ListPage returns one page of this cluster's instances in every state, terminated included,
// so a terminal instance is positive evidence rather than an absence.
func (l *Launcher) ListPage(ctx context.Context, cluster, token string) ([]appdir.ProviderResource, string, error) {
	if !safeID.MatchString(cluster) {
		return nil, "", errors.New("invalid cluster")
	}
	form := url.Values{
		"Action": {"DescribeInstances"}, "Version": {ec2APIVersion}, "MaxResults": {listPageSize},
		"Filter.1.Name": {"tag:" + clusterTagKey}, "Filter.1.Value.1": {cluster},
	}
	if token != "" {
		form.Set("NextToken", token)
	}
	return l.describe(ctx, form, cluster)
}

// List returns every page of this cluster's instances.
func (l *Launcher) List(ctx context.Context, cluster string) ([]appdir.ProviderResource, error) {
	return l.allPages(func(token string) ([]appdir.ProviderResource, string, error) {
		return l.ListPage(ctx, cluster, token)
	})
}

// InspectAllocation finds every instance carrying one allocation's tag, in every state.
func (l *Launcher) InspectAllocation(ctx context.Context, cluster, allocation string) ([]appdir.ProviderResource, error) {
	if !safeID.MatchString(cluster) || !safeID.MatchString(allocation) {
		return nil, errors.New("invalid cluster or allocation")
	}
	return l.allPages(func(token string) ([]appdir.ProviderResource, string, error) {
		form := url.Values{
			"Action": {"DescribeInstances"}, "Version": {ec2APIVersion}, "MaxResults": {listPageSize},
			"Filter.1.Name": {"tag:" + clusterTagKey}, "Filter.1.Value.1": {cluster},
			"Filter.2.Name": {"tag:" + allocationTagKey}, "Filter.2.Value.1": {allocation},
		}
		if token != "" {
			form.Set("NextToken", token)
		}
		return l.describe(ctx, form, cluster)
	})
}

// InspectRef describes one instance by ID. EC2 answers InvalidInstanceID.NotFound once a
// terminated instance has aged out, which is authoritative absence for an instance that existed.
func (l *Launcher) InspectRef(ctx context.Context, ref string) (appdir.ProviderResource, bool, error) {
	if !instanceID.MatchString(ref) {
		return appdir.ProviderResource{}, false, errors.New("invalid instance reference")
	}
	form := url.Values{"Action": {"DescribeInstances"}, "Version": {ec2APIVersion}, "InstanceId.1": {ref}}
	found, _, err := l.describe(ctx, form, "")
	var apiErr *ec2Error
	if errors.As(err, &apiErr) && apiErr.Code == "InvalidInstanceID.NotFound" {
		return appdir.ProviderResource{}, false, nil
	}
	if err != nil {
		return appdir.ProviderResource{}, false, err
	}
	for _, r := range found {
		if r.Ref == ref {
			return r, true, nil
		}
	}
	return appdir.ProviderResource{}, false, errors.New("EC2 describe by ID did not return the instance")
}

func (l *Launcher) allPages(page func(token string) ([]appdir.ProviderResource, string, error)) ([]appdir.ProviderResource, error) {
	var out []appdir.ProviderResource
	seen := map[string]bool{}
	token := ""
	for range maxListPages {
		items, next, err := page(token)
		if err != nil {
			return nil, err
		}
		out = append(out, items...)
		if next == "" {
			return out, nil
		}
		if seen[next] {
			return nil, errors.New("EC2 listing repeated a page token")
		}
		seen[next], token = true, next
	}
	return nil, errors.New("EC2 listing did not finish")
}

// instancePhases maps EC2 instance states onto allocator phases. Only terminated is terminal:
// a stopped instance still owns its volumes and interfaces.
var instancePhases = map[string]string{
	"pending": appdir.PhasePending, "running": appdir.PhaseRunning,
	"stopping": appdir.PhaseStopping, "shutting-down": appdir.PhaseStopping,
	"stopped": appdir.PhaseStopped, "terminated": appdir.PhaseTerminal,
}

type describeResponse struct {
	NextToken    string `xml:"nextToken"`
	Reservations []struct {
		Owner     string `xml:"ownerId"`
		Instances []struct {
			ID           string `xml:"instanceId"`
			State        string `xml:"instanceState>name"`
			Image        string `xml:"imageId"`
			InstanceType string `xml:"instanceType"`
			Subnet       string `xml:"subnetId"`
			Zone         string `xml:"placement>availabilityZone"`
			Groups       []struct {
				ID string `xml:"groupId"`
			} `xml:"groupSet>item"`
			InstanceProfile string `xml:"iamInstanceProfile>arn"`
			Tags            []struct {
				Key   string `xml:"key"`
				Value string `xml:"value"`
			} `xml:"tagSet>item"`
		} `xml:"instancesSet>item"`
	} `xml:"reservationSet>item"`
}

// describe runs one DescribeInstances page. With a cluster, instances not tagged for it are
// dropped; an unknown instance state is an error, never a guess.
func (l *Launcher) describe(ctx context.Context, form url.Values, cluster string) ([]appdir.ProviderResource, string, error) {
	var out describeResponse
	if err := l.call(ctx, form, &out); err != nil {
		return nil, "", err
	}
	var resources []appdir.ProviderResource
	for _, r := range out.Reservations {
		for _, i := range r.Instances {
			phase, known := instancePhases[i.State]
			if !instanceID.MatchString(i.ID) || !known {
				return nil, "", errors.New("EC2 list returned an invalid instance or state")
			}
			groups := make([]string, 0, len(i.Groups))
			for _, g := range i.Groups {
				groups = append(groups, g.ID)
			}
			sort.Strings(groups)
			res := appdir.ProviderResource{
				Ref: i.ID, Phase: phase, Running: phase == appdir.PhasePending || phase == appdir.PhaseRunning,
				Profile:   profileID(i.Image, i.InstanceType, i.Subnet, strings.Join(groups, ","), i.InstanceProfile),
				Placement: r.Owner + "/" + l.profile.Region + "/" + i.Subnet,
			}
			if l.profile.AvailabilityZone != "" && i.Zone != l.profile.AvailabilityZone {
				// The pinned subnet still defines the persisted placement key. Refuse an
				// instance whose independent zone observation disagrees with the catalog.
				res.Placement += "/" + i.Zone
			}
			tagged := cluster == ""
			for _, tag := range i.Tags {
				switch tag.Key {
				case allocationTagKey:
					res.AllocationID = tag.Value
				case clusterTagKey:
					tagged = tagged || tag.Value == cluster
				}
			}
			if tagged {
				resources = append(resources, res)
			}
		}
	}
	return resources, out.NextToken, nil
}

// Terminate is idempotent: an instance that no longer exists is already terminated.
func (l *Launcher) Terminate(ctx context.Context, ref string) error {
	if !instanceID.MatchString(ref) {
		return errors.New("invalid instance reference")
	}
	err := l.call(ctx, url.Values{"Action": {"TerminateInstances"}, "Version": {ec2APIVersion}, "InstanceId.1": {ref}}, nil)
	var apiErr *ec2Error
	if errors.As(err, &apiErr) && apiErr.Code == "InvalidInstanceID.NotFound" {
		return nil
	}
	return err
}

type ec2Error struct {
	Code   string
	Status int
}

func (e *ec2Error) Error() string { return fmt.Sprintf("EC2 API %d %s", e.Status, e.Code) }

// call signs one Query API request. Known request-rejection codes are definitely not created;
// transport failures and server errors stay ambiguous for reconciliation.
func (l *Launcher) call(ctx context.Context, form url.Values, out any) error {
	body := form.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://ec2."+l.profile.Region+".amazonaws.com/", strings.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
	credentials, err := l.credentials.Retrieve(ctx)
	if err != nil {
		return fmt.Errorf("%w: EC2 launcher credentials unavailable", appdir.ErrNotCreated)
	}
	if err := v4.NewSigner().SignHTTP(ctx, credentials, req, digest([]byte(body)), "ec2", l.profile.Region, time.Now()); err != nil {
		return fmt.Errorf("%w: could not sign EC2 request", appdir.ErrNotCreated)
	}
	resp, err := l.http.Do(req)
	if err != nil {
		return errors.New("EC2 request outcome unknown")
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return errors.New("EC2 response unreadable")
	}
	if resp.StatusCode != http.StatusOK {
		var failure struct {
			Code string `xml:"Errors>Error>Code"`
		}
		_ = xml.Unmarshal(raw, &failure)
		apiErr := &ec2Error{Code: failure.Code, Status: resp.StatusCode}
		if code := createRejections[failure.Code]; resp.StatusCode >= 400 && resp.StatusCode < 500 &&
			code != "" && form.Get("Action") == "RunInstances" {
			return fmt.Errorf("%w: %w", code, apiErr)
		}
		return apiErr
	}
	if out != nil && xml.Unmarshal(raw, out) != nil {
		return errors.New("invalid EC2 response")
	}
	return nil
}

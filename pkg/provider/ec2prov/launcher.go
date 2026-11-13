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
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/signer/v4"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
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
	safeID     = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,64}$`)
	sha256Hex  = regexp.MustCompile(`^[a-f0-9]{64}$`)
	agentPath  = regexp.MustCompile(`^/[a-zA-Z0-9._/-]{1,200}$`)
	notCreated = map[string]bool{
		// The request was rejected before any instance could exist.
		"InsufficientInstanceCapacity": true, "InstanceLimitExceeded": true, "Unsupported": true,
		"InvalidParameterValue": true, "InvalidParameterCombination": true, "InvalidAMIID.NotFound": true,
		"InvalidSubnetID.NotFound": true, "InvalidGroup.NotFound": true, "UnauthorizedOperation": true,
		"VcpuLimitExceeded": true, "MissingParameter": true,
	}
)

// LaunchProfile extends the verified worker profile with the bootstrap inputs.
type LaunchProfile struct {
	Profile
	// ControlURL is the HTTPS control-plane API the worker enrolls with.
	ControlURL string
	// AgentPath and AgentSHA256 pin the trusted agent binary baked into the AMI.
	AgentPath, AgentSHA256 string
	AppPort, IngressPort   int
}

func (p LaunchProfile) validate() error {
	u, err := url.Parse(p.ControlURL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" ||
		strings.ContainsAny(p.ControlURL, "'\"\\$`\n\r ") {
		return errors.New("EC2 launcher requires an HTTPS control URL")
	}
	if !agentPath.MatchString(p.AgentPath) || strings.Contains(p.AgentPath, "..") || !sha256Hex.MatchString(p.AgentSHA256) {
		return errors.New("EC2 launcher requires a pinned trusted agent path and SHA-256")
	}
	if p.AppPort < 1 || p.AppPort > 65535 || p.IngressPort < 1 || p.IngressPort > 65535 || p.AppPort == p.IngressPort {
		return errors.New("EC2 launcher requires distinct app and ingress ports")
	}
	for _, v := range []string{p.Image, p.InstanceType, p.Subnet, p.SecurityGroup} {
		if !safeID.MatchString(v) {
			return errors.New("EC2 launcher profile identifiers are invalid")
		}
	}
	return nil
}

// Launcher implements appdir.PreparedRevisionProvider for EC2.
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
	if _, err := NewIdentityVerifier(profile.Profile, credentials); err != nil {
		return nil, err
	}
	if err := profile.validate(); err != nil {
		return nil, err
	}
	return &Launcher{profile: profile, credentials: credentials, http: &http.Client{
		Transport: transport, Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

// UserData renders the boot script. It holds identifiers and the pinned agent digest only:
// no credential, token or secret. Enrollment happens over the operator relay FIFOs, opened
// read-write so neither open blocks before the relay channel attaches: the worker's one key
// line waits in the pipe buffer, and its challenge read waits for the relay's write.
func (l *Launcher) UserData(allocation string) (string, error) {
	if !safeID.MatchString(allocation) {
		return "", errors.New("invalid allocation ID")
	}
	p := l.profile
	control := strings.TrimRight(p.ControlURL, "/")
	return fmt.Sprintf(`#!/bin/sh
# SemaphoreInf prepared worker bootstrap. Contains no credentials.
set -eu
umask 077
agent='%s'
echo '%s  '"$agent" | sha256sum -c - >/dev/null
install -d -m 0700 /run/semaphore/relay /var/lib/semaphore/artifacts
mkfifo /run/semaphore/relay/to-worker /run/semaphore/relay/from-worker
token=$(curl -sf -X PUT -H 'X-aws-ec2-metadata-token-ttl-seconds: 60' http://169.254.169.254/latest/api/token)
address=$(curl -sf -H "X-aws-ec2-metadata-token: $token" http://169.254.169.254/latest/meta-data/local-ipv4)
SEMA_API_URL='%s' exec "$agent" prepared-worker --enroll-stdio --identity ec2 \
  --allocation '%s' --artifact-root /var/lib/semaphore/artifacts \
  --advertise-host "$address" --base-port %d --ingress-port %d \
  0<>/run/semaphore/relay/to-worker 1<>/run/semaphore/relay/from-worker
`, p.AgentPath, p.AgentSHA256, control, allocation, p.AppPort, p.IngressPort), nil
}

func (l *Launcher) Create(context.Context, appdir.CreateRequest) (appdir.CreateResult, error) {
	return appdir.CreateResult{}, fmt.Errorf("%w: the EC2 launcher runs prepared organization revisions only", appdir.ErrNotCreated)
}

// CreatePreparedRevision launches one instance. The allocation ID is the client token, so a
// retried or ambiguous call can never create a second instance for the same allocation.
func (l *Launcher) CreatePreparedRevision(ctx context.Context, req appdir.CreateRequest) (appdir.CreateResult, error) {
	if req.Organization == "" || req.Revision == "" || req.ArtifactSHA256 == "" || req.ResolvedImage == nil ||
		req.AgentToken != "" || !safeID.MatchString(req.AllocationID) || !safeID.MatchString(req.Cluster) {
		return appdir.CreateResult{}, fmt.Errorf("%w: not an exact prepared revision request", appdir.ErrNotCreated)
	}
	script, err := l.UserData(req.AllocationID)
	if err != nil {
		return appdir.CreateResult{}, fmt.Errorf("%w: %w", appdir.ErrNotCreated, err)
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

// List returns this cluster's instances by tag, including ones still starting or stopping.
func (l *Launcher) List(ctx context.Context, cluster string) ([]appdir.ProviderResource, error) {
	if !safeID.MatchString(cluster) {
		return nil, errors.New("invalid cluster")
	}
	form := url.Values{
		"Action": {"DescribeInstances"}, "Version": {ec2APIVersion},
		"Filter.1.Name": {"tag:" + clusterTagKey}, "Filter.1.Value.1": {cluster},
		"Filter.2.Name": {"instance-state-name"},
	}
	for i, state := range []string{"pending", "running", "stopping", "stopped", "shutting-down"} {
		form.Set("Filter.2.Value."+strconv.Itoa(i+1), state)
	}
	var out struct {
		Reservations []struct {
			Instances []struct {
				ID    string `xml:"instanceId"`
				State string `xml:"instanceState>name"`
				Tags  []struct {
					Key   string `xml:"key"`
					Value string `xml:"value"`
				} `xml:"tagSet>item"`
			} `xml:"instancesSet>item"`
		} `xml:"reservationSet>item"`
	}
	if err := l.call(ctx, form, &out); err != nil {
		return nil, err
	}
	var resources []appdir.ProviderResource
	for _, r := range out.Reservations {
		for _, i := range r.Instances {
			if !instanceID.MatchString(i.ID) {
				return nil, errors.New("EC2 list returned an invalid instance")
			}
			res := appdir.ProviderResource{Ref: i.ID, Running: i.State == "pending" || i.State == "running"}
			tagged := false
			for _, tag := range i.Tags {
				switch tag.Key {
				case allocationTagKey:
					res.AllocationID = tag.Value
				case clusterTagKey:
					tagged = tag.Value == cluster
				}
			}
			if tagged {
				resources = append(resources, res)
			}
		}
	}
	return resources, nil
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
		if resp.StatusCode < 500 && notCreated[failure.Code] && form.Get("Action") == "RunInstances" {
			return fmt.Errorf("%w: %w", appdir.ErrNotCreated, apiErr)
		}
		return apiErr
	}
	if out != nil && xml.Unmarshal(raw, out) != nil {
		return errors.New("invalid EC2 response")
	}
	return nil
}

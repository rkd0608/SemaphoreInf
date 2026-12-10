package ec2prov

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// BuildVMProfile identifies one operator-provisioned build AMI and private
// network. The AMI must contain the pinned rootless guest and one EBS root disk.
type BuildVMProfile struct {
	Account       string `json:"account"`
	Region        string `json:"region"`
	Image         string `json:"image"`
	Subnet        string `json:"subnet"`
	SecurityGroup string `json:"security_group"`
	RootDevice    string `json:"root_device"`
	Namespace     string `json:"namespace"`
}

const buildVMInstanceType = "c7i.xlarge"

var buildAttemptID = regexp.MustCompile(`^bld_[a-f0-9]{64}-f[1-9][0-9]*$`)

type BuildVMJournal interface {
	AdmitBuildVMDispatch(context.Context, appdir.BuildJob, string) error
	ReadBuildVMDispatch(context.Context, string) (appdir.BuildVMDispatch, error)
	FenceBuildVMDispatch(context.Context, string) (appdir.BuildVMDispatch, error)
	RejectBuildVMDispatch(context.Context, string) error
}

// BuildExecutor reuses the EC2 query, inventory and child cleanup code. It never
// uses the serving worker profile's instance identity or bootstrap script.
type BuildExecutor struct {
	profile BuildVMProfile
	cluster string
	journal BuildVMJournal
	ec2     *Launcher
}

var _ appdir.BuildExecutor = (*BuildExecutor)(nil)

func NewBuildExecutor(profile BuildVMProfile, journal BuildVMJournal, credentials aws.CredentialsProvider, transport http.RoundTripper) (*BuildExecutor, error) {
	cluster := "plan29-build-" + profile.Namespace
	if journal == nil || credentials == nil || !accountID.MatchString(profile.Account) || !regionName.MatchString(profile.Region) ||
		profile.Namespace == "" || !safeID.MatchString(cluster) || !safeID.MatchString(profile.Image) ||
		!safeID.MatchString(profile.Subnet) || !safeID.MatchString(profile.SecurityGroup) ||
		!strings.HasPrefix(profile.Image, "ami-") || !strings.HasPrefix(profile.Subnet, "subnet-") ||
		!strings.HasPrefix(profile.SecurityGroup, "sg-") || (profile.RootDevice != "/dev/sda1" && profile.RootDevice != "/dev/xvda") {
		return nil, errors.New("EC2 build executor requires a pinned AMI, private network, account, namespace and dispatch journal")
	}
	client := &Launcher{
		profile:     LaunchProfile{Profile: Profile{Region: profile.Region}},
		credentials: credentials,
		http: &http.Client{
			Transport: transport, Timeout: 30 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
	return &BuildExecutor{profile: profile, cluster: cluster, journal: journal, ec2: client}, nil
}

func (b *BuildExecutor) token(attempt string) string {
	return digest([]byte(b.cluster + "/" + attempt))
}

func (b *BuildExecutor) Start(ctx context.Context, job appdir.BuildJob, attempt string) (appdir.BuildExecutionObservation, error) {
	observation := appdir.BuildExecutionObservation{AttemptID: attempt, State: "unknown"}
	if !buildAttemptID.MatchString(attempt) || attempt != job.ID+"-f"+strconv.FormatInt(job.Fence, 10) {
		return observation, appdir.ErrInvalid
	}
	if err := b.journal.AdmitBuildVMDispatch(ctx, job, attempt); err != nil {
		return observation, err
	}
	p, token := b.profile, b.token(attempt)
	form := url.Values{
		"Action": {"RunInstances"}, "Version": {ec2APIVersion},
		"ImageId": {p.Image}, "InstanceType": {buildVMInstanceType}, "MinCount": {"1"}, "MaxCount": {"1"},
		"ClientToken":                                  {token},
		"InstanceInitiatedShutdownBehavior":            {"terminate"},
		"MetadataOptions.HttpEndpoint":                 {"disabled"},
		"NetworkInterface.1.DeviceIndex":               {"0"},
		"NetworkInterface.1.SubnetId":                  {p.Subnet},
		"NetworkInterface.1.SecurityGroupId.1":         {p.SecurityGroup},
		"NetworkInterface.1.AssociatePublicIpAddress":  {"false"},
		"NetworkInterface.1.DeleteOnTermination":       {"true"},
		"BlockDeviceMapping.1.DeviceName":              {p.RootDevice},
		"BlockDeviceMapping.1.Ebs.Encrypted":           {"true"},
		"BlockDeviceMapping.1.Ebs.DeleteOnTermination": {"true"},
		"BlockDeviceMapping.1.Ebs.VolumeType":          {"gp3"},
		"BlockDeviceMapping.1.Ebs.VolumeSize":          {"40"},
	}
	for i, kind := range []string{"instance", "volume", "network-interface"} {
		prefix := "TagSpecification." + strconv.Itoa(i+1) + "."
		form.Set(prefix+"ResourceType", kind)
		form.Set(prefix+"Tag.1.Key", allocationTagKey)
		form.Set(prefix+"Tag.1.Value", token)
		form.Set(prefix+"Tag.2.Key", clusterTagKey)
		form.Set(prefix+"Tag.2.Value", b.cluster)
	}
	var out struct {
		Instances []struct {
			ID string `xml:"instanceId"`
		} `xml:"instancesSet>item"`
	}
	if err := b.ec2.call(ctx, form, &out); err != nil {
		if !errors.Is(err, appdir.ErrNotCreated) {
			return observation, err
		}
		if err := b.journal.RejectBuildVMDispatch(ctx, attempt); err != nil {
			return observation, err
		}
		observation.State = "stopped"
		return observation, nil
	}
	if len(out.Instances) != 1 || !instanceID.MatchString(out.Instances[0].ID) {
		return observation, appdir.ErrBuildExecutionUnknown
	}
	// RunInstances observes admission, not completion or guest readiness.
	observation.Handle = out.Instances[0].ID
	return observation, nil
}

func (b *BuildExecutor) Inspect(ctx context.Context, attempt string) (appdir.BuildExecutionObservation, error) {
	if !buildAttemptID.MatchString(attempt) {
		return appdir.BuildExecutionObservation{}, appdir.ErrInvalid
	}
	phase, err := b.journal.ReadBuildVMDispatch(ctx, attempt)
	if err != nil {
		return appdir.BuildExecutionObservation{}, err
	}
	return b.observe(ctx, attempt, phase, false)
}

func (b *BuildExecutor) Stop(ctx context.Context, attempt string) (appdir.BuildExecutionObservation, error) {
	if !buildAttemptID.MatchString(attempt) {
		return appdir.BuildExecutionObservation{}, appdir.ErrInvalid
	}
	phase, err := b.journal.FenceBuildVMDispatch(ctx, attempt)
	if err != nil {
		return appdir.BuildExecutionObservation{}, err
	}
	return b.observe(ctx, attempt, phase, true)
}

func (b *BuildExecutor) observe(ctx context.Context, attempt string, phase appdir.BuildVMDispatch, stopping bool) (appdir.BuildExecutionObservation, error) {
	out := appdir.BuildExecutionObservation{AttemptID: attempt, State: "unknown"}
	switch phase {
	case appdir.BuildVMFenced, appdir.BuildVMRejected:
		out.State = "stopped"
		return out, nil
	case appdir.BuildVMDispatched:
	default:
		return out, nil
	}
	token := b.token(attempt)
	resources, err := b.ec2.allPages(func(next string) ([]appdir.ProviderResource, string, error) {
		form := url.Values{
			"Action": {"DescribeInstances"}, "Version": {ec2APIVersion}, "MaxResults": {listPageSize},
			"Filter.1.Name": {"tag:" + clusterTagKey}, "Filter.1.Value.1": {b.cluster},
			"Filter.2.Name": {"tag:" + allocationTagKey}, "Filter.2.Value.1": {token},
			"Filter.3.Name": {"client-token"}, "Filter.3.Value.1": {token},
		}
		if next != "" {
			form.Set("NextToken", next)
		}
		return b.ec2.describe(ctx, form, b.cluster)
	})
	if err != nil || len(resources) == 0 {
		return out, err // EC2's eventually consistent empty listing isn't a stop receipt.
	}
	p, vm := b.profile, resources[0]
	if len(resources) != 1 || vm.AllocationID != token ||
		vm.Placement != p.Account+"/"+p.Region+"/"+p.Subnet ||
		vm.Profile != profileID(p.Image, buildVMInstanceType, p.Subnet, p.SecurityGroup, "") {
		return out, appdir.ErrBuildExecutionUnknown
	}
	out.Handle = vm.Ref
	if vm.Phase != appdir.PhaseTerminal {
		if stopping {
			return out, b.ec2.Terminate(ctx, vm.Ref)
		}
		if vm.Phase == appdir.PhaseRunning {
			out.State = "running"
		}
		return out, nil
	}
	children, err := b.ec2.InspectChildren(ctx, b.cluster, token)
	if err != nil {
		return out, err
	}
	out.State = "stopped"
	for _, child := range children {
		if child.Gone {
			continue
		}
		out.State = "unknown"
		if stopping && child.Deletable {
			if err := b.ec2.DeleteChild(ctx, child); err != nil {
				return out, err
			}
		}
	}
	return out, nil
}

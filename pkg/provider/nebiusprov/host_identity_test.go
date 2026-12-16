package nebiusprov

import (
	"context"
	"errors"
	common "github.com/nebius/gosdk/proto/nebius/common/v1"
	compute "github.com/nebius/gosdk/proto/nebius/compute/v1"
	vpc "github.com/nebius/gosdk/proto/nebius/vpc/v1"
	cs "github.com/nebius/gosdk/services/nebius/compute/v1"
	vs "github.com/nebius/gosdk/services/nebius/vpc/v1"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"google.golang.org/grpc"
	"strings"
	"testing"
	"time"
)

type hostInstances struct {
	cs.InstanceService
	i *compute.Instance
}

func (s hostInstances) Get(context.Context, *compute.GetInstanceRequest, ...grpc.CallOption) (*compute.Instance, error) {
	return s.i, nil
}

type hostDisks struct {
	cs.DiskService
	d *compute.Disk
}

func (s hostDisks) Get(context.Context, *compute.GetDiskRequest, ...grpc.CallOption) (*compute.Disk, error) {
	return s.d, nil
}

type hostSubnets struct {
	vs.SubnetService
	s *vpc.Subnet
}

func (s hostSubnets) Get(context.Context, *vpc.GetSubnetRequest, ...grpc.CallOption) (*vpc.Subnet, error) {
	return s.s, nil
}

type hostGroups struct {
	vs.SecurityGroupService
	g *vpc.SecurityGroup
}

func (s hostGroups) Get(context.Context, *vpc.GetSecurityGroupRequest, ...grpc.CallOption) (*vpc.SecurityGroup, error) {
	return s.g, nil
}

type hostRules struct {
	vs.SecurityRuleService
	pages map[string]*vpc.ListSecurityRulesResponse
	fail  bool
	calls int
}

func (s *hostRules) List(_ context.Context, q *vpc.ListSecurityRulesRequest, _ ...grpc.CallOption) (*vpc.ListSecurityRulesResponse, error) {
	s.calls++
	if s.fail && q.PageToken != "" {
		return nil, errors.New("page unavailable")
	}
	return s.pages[q.PageToken], nil
}
func TestRetainedHostIndependentObservation(t *testing.T) {
	for _, tc := range []string{"valid", "wrong image", "foreign attachment", "extra disk", "public IP", "wrong shape", "missing host label", "policy drift", "page error", "token loop", "worker proof", "other host", "expired", "nil instance"} {
		t.Run(tc, func(t *testing.T) {
			p := fakeProfile()
			p.Private = true
			p.WorkerPath = "link"
			p.ICEUDPPort = 0
			md := func(id, parent, name string) *common.ResourceMetadata {
				return &common.ResourceMetadata{Id: id, ParentId: parent, Name: name}
			}
			r := &vpc.SecurityRule{Metadata: md("rule-one", p.SecurityGroup, "rule"), Spec: &vpc.SecurityRuleSpec{Protocol: vpc.RuleProtocol_TCP}, Status: &vpc.SecurityRuleStatus{State: vpc.SecurityRuleStatus_READY}}
			digest, _ := NetworkPolicyDigest([]*vpc.SecurityRule{r})
			profile := RetainedHostProfile{p, "network-one", digest}
			id, place := profile.Identity()
			q := appdir.HostChallenge{Host: "host-one", Ref: "instance-one", Profile: id, Placement: place, HostEpoch: 1, ExpiresAt: time.Now().Add(time.Minute)}
			i := &compute.Instance{Metadata: md(q.Ref, p.Project, q.Host), Spec: &compute.InstanceSpec{Resources: &compute.ResourcesSpec{Platform: p.Platform, Size: &compute.ResourcesSpec_Preset{Preset: p.Preset}}, NetworkInterfaces: []*compute.NetworkInterfaceSpec{{SubnetId: p.Subnet, SecurityGroups: []*compute.SecurityGroup{{Id: p.SecurityGroup}}}}, BootDisk: &compute.AttachedDiskSpec{AttachMode: compute.AttachedDiskSpec_READ_WRITE, Type: &compute.AttachedDiskSpec_ManagedDisk{ManagedDisk: &compute.ManagedDisk{Name: "boot"}}}}, Status: &compute.InstanceStatus{State: compute.InstanceStatus_RUNNING, NetworkInterfaces: []*compute.NetworkInterfaceStatus{{IpAddress: &compute.IPAddressStatus{Address: "10.1.2.3/32"}}}, DiskAttachments: []*compute.DiskAttachmentStatus{{Id: "disk-one", Name: "boot", IsManaged: true}}}}
			i.Metadata.Labels = map[string]string{"semaphore.host": q.Host}
			d := &compute.Disk{Metadata: md("disk-one", p.Project, "boot"), Spec: &compute.DiskSpec{Source: &compute.DiskSpec_SourceImageId{SourceImageId: p.ImageID}}, Status: &compute.DiskStatus{State: compute.DiskStatus_READY, SourceImageId: p.ImageID, ReadWriteAttachment: q.Ref, SizeBytes: p.DiskGiB << 30}}
			subnet := &vpc.Subnet{Metadata: md(p.Subnet, p.Project, "subnet"), Spec: &vpc.SubnetSpec{NetworkId: profile.NetworkID}}
			group := &vpc.SecurityGroup{Metadata: md(p.SecurityGroup, p.Project, "group"), Spec: &vpc.SecurityGroupSpec{NetworkId: profile.NetworkID}, Status: &vpc.SecurityGroupStatus{State: vpc.SecurityGroupStatus_READY}}
			rules := &hostRules{pages: map[string]*vpc.ListSecurityRulesResponse{"": {NextPageToken: "next"}, "next": {Items: []*vpc.SecurityRule{r}}}}
			proof := ProveHostChallenge(HostLaunchCredential(fakeLaunchKey, q.Host), q)
			switch tc {
			case "wrong image":
				d.Status.SourceImageId = "image-other"
			case "foreign attachment":
				d.Status.ReadWriteAttachment = "instance-other"
			case "extra disk":
				i.Spec.SecondaryDisks = []*compute.AttachedDiskSpec{{}}
			case "public IP":
				i.Spec.NetworkInterfaces[0].PublicIpAddress = &compute.PublicIPAddress{}
			case "wrong shape":
				i.Spec.Resources.Platform = "wrong"
			case "missing host label":
				i.Metadata.Labels = map[string]string{allocationLabel: q.Host}
			case "policy drift":
				r.Spec.Priority = 99
			case "page error":
				rules.fail = true
			case "token loop":
				rules.pages["next"] = &vpc.ListSecurityRulesResponse{NextPageToken: "next"}
			case "worker proof":
				proof = ProveChallenge(LaunchCredential(fakeLaunchKey, q.Host), appdir.WorkerChallenge{})
			case "other host":
				q.Host = "host-other"
			case "expired":
				q.ExpiresAt = time.Now().Add(-time.Minute)
			case "nil instance":
				i = nil
			}
			v, err := NewHostIdentityVerifier(profile, hostInstances{i: i}, hostDisks{d: d}, hostSubnets{s: subnet}, hostGroups{g: group}, rules, fakeLaunchKey)
			if err != nil {
				t.Fatal(err)
			}
			got, err := v.VerifyHost(t.Context(), q, proof)
			if tc == "valid" {
				if err != nil || got.PrivateHost != "10.1.2.3" || rules.calls != 2 {
					t.Fatalf("%+v %v calls=%d", got, err, rules.calls)
				}
			} else if err == nil {
				t.Fatal("unsafe observation accepted")
			}
		})
	}
}
func TestRetainedHostProfilePin(t *testing.T) {
	p := RetainedHostProfile{Machine: fakeProfile(), NetworkID: "network-one", NetworkPolicySHA256: strings.Repeat("a", 64)}
	if p.Validate() == nil {
		t.Fatal("public host accepted")
	}
	p.Machine.Private = true
	p.Machine.WorkerPath = "link"
	p.Machine.ICEUDPPort = 0
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	id, _ := p.Identity()
	p.Machine.ImageID = "image-other"
	changed, _ := p.Identity()
	if id == changed {
		t.Fatal("image omitted from identity")
	}
}

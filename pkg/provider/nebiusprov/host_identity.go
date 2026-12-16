package nebiusprov

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"time"

	compute "github.com/nebius/gosdk/proto/nebius/compute/v1"
	vpc "github.com/nebius/gosdk/proto/nebius/vpc/v1"
	computesdk "github.com/nebius/gosdk/services/nebius/compute/v1"
	vpcsdk "github.com/nebius/gosdk/services/nebius/vpc/v1"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"google.golang.org/protobuf/proto"
)

// RetainedHostProfile selects one private, pre-provisioned host class. This is
// independent enrollment observation, not permission to launch or qualification.
type RetainedHostProfile struct {
	Machine             Profile `json:"machine"`
	NetworkID           string  `json:"network_id"`
	NetworkPolicySHA256 string  `json:"network_policy_sha256"`
}

func (p RetainedHostProfile) Validate() error {
	if err := p.Machine.Validate(); err != nil {
		return err
	}
	if !p.Machine.Private || p.Machine.WorkerPath != "link" || !nebiusID.MatchString(p.NetworkID) || !digestHex.MatchString(p.NetworkPolicySHA256) {
		return errors.New("retained hosts require private link networking and a reviewed network policy digest")
	}
	return nil
}
func (p RetainedHostProfile) Identity() (string, string) {
	raw, _ := json.Marshal(p)
	sum := sha256.Sum256(raw)
	return "nebius:" + hex.EncodeToString(sum[:]), p.Machine.placement()
}

// HostLaunchCredential is raw key material, deliberately distinct from ordinary
// worker credentials. Only its hex encoding belongs in a private bootstrap file.
func HostLaunchCredential(key []byte, host string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte("sema-nebius-host-launch-v1\x00" + host))
	return m.Sum(nil)
}
func ProveHostChallenge(key []byte, q appdir.HostChallenge) string {
	m := hmac.New(sha256.New, key)
	m.Write(q.Binding())
	return hex.EncodeToString(m.Sum(nil))
}

// NetworkPolicyDigest covers exact rule specs, including priority and direction,
// independent of API ordering or generated resource IDs. Callers must read every
// page first. A digest is a review pin; it does not declare the policy safe.
func NetworkPolicyDigest(rules []*vpc.SecurityRule) (string, error) {
	specs := make([]string, 0, len(rules))
	for _, r := range rules {
		if r.GetSpec() == nil || r.GetStatus().GetState() != vpc.SecurityRuleStatus_READY {
			return "", errors.New("network policy is not ready")
		}
		b, e := (proto.MarshalOptions{Deterministic: true}).Marshal(r.GetSpec())
		if e != nil {
			return "", e
		}
		specs = append(specs, hex.EncodeToString(b))
	}
	sort.Strings(specs)
	b, _ := json.Marshal(specs)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

type HostIdentityVerifier struct {
	profile   RetainedHostProfile
	instances computesdk.InstanceService
	disks     computesdk.DiskService
	subnets   vpcsdk.SubnetService
	groups    vpcsdk.SecurityGroupService
	rules     vpcsdk.SecurityRuleService
	key       []byte
}

func NewHostIdentityVerifier(p RetainedHostProfile, i computesdk.InstanceService, d computesdk.DiskService, s vpcsdk.SubnetService, g vpcsdk.SecurityGroupService, r vpcsdk.SecurityRuleService, key []byte) (*HostIdentityVerifier, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	if i == nil || d == nil || s == nil || g == nil || r == nil || len(key) != 32 {
		return nil, errors.New("host observer requires independent compute/network read services and a 32-byte launch key")
	}
	return &HostIdentityVerifier{p, i, d, s, g, r, append([]byte(nil), key...)}, nil
}
func (v *HostIdentityVerifier) VerifyHost(ctx context.Context, q appdir.HostChallenge, proof string) (appdir.HostIdentity, error) {
	empty := appdir.HostIdentity{}
	id, placement := v.profile.Identity()
	if !safeID.MatchString(q.Host) || !nebiusID.MatchString(q.Ref) || q.Profile != id || q.Placement != placement || !time.Now().Before(q.ExpiresAt) {
		return empty, appdir.ErrUnauthorized
	}
	key := HostLaunchCredential(v.key, q.Host)
	defer clear(key)
	want := ProveHostChallenge(key, q)
	if !hmac.Equal([]byte(want), []byte(proof)) {
		return empty, appdir.ErrUnauthorized
	}
	return v.InspectHost(ctx, q.Host, q.Ref)
}

// InspectHost is the controller-side read-only observation of existing capacity.
// Enrollment additionally requires the host-held proof checked by VerifyHost.
func (v *HostIdentityVerifier) InspectHost(ctx context.Context, host, ref string) (appdir.HostIdentity, error) {
	empty := appdir.HostIdentity{}
	id, placement := v.profile.Identity()
	if !safeID.MatchString(host) || !nebiusID.MatchString(ref) {
		return empty, appdir.ErrInvalid
	}
	q := appdir.HostChallenge{Host: host, Ref: ref}
	i, err := v.instances.Get(ctx, &compute.GetInstanceRequest{Id: q.Ref})
	if err != nil {
		return empty, err
	}
	// Reuse private route/project/shape inspection, with a host-specific label.
	p := v.profile.Machine
	if i == nil || i.GetMetadata() == nil {
		return empty, appdir.ErrUnauthorized
	}
	if i.GetMetadata().GetLabels()["semaphore.host"] != q.Host || i.GetStatus().GetReconciling() {
		return empty, appdir.ErrUnauthorized
	}
	// Ordinary worker labels are never accepted as host authority.
	copy := proto.Clone(i).(*compute.Instance)
	copy.Metadata.Labels = map[string]string{allocationLabel: q.Host}
	route, err := (&IdentityVerifier{profile: p}).check(copy, appdir.WorkerChallenge{ProviderRef: q.Ref, Allocation: q.Host})
	if err != nil {
		return empty, appdir.ErrUnauthorized
	}
	if len(i.GetSpec().GetNetworkInterfaces()[0].GetAliases()) != 0 {
		return empty, appdir.ErrUnauthorized
	}
	spec := i.GetSpec()
	boot := spec.GetBootDisk()
	attachments := i.GetStatus().GetDiskAttachments()
	if boot.GetManagedDisk() == nil || boot.GetAttachMode() != compute.AttachedDiskSpec_READ_WRITE || len(spec.GetSecondaryDisks()) != 0 || len(spec.GetFilesystems()) != 0 || len(attachments) != 1 {
		return empty, appdir.ErrUnauthorized
	}
	a := attachments[0]
	if !a.GetIsManaged() || a.GetName() != boot.GetManagedDisk().GetName() || !nebiusID.MatchString(a.GetId()) {
		return empty, appdir.ErrUnauthorized
	}
	d, err := v.disks.Get(ctx, &compute.GetDiskRequest{Id: a.GetId()})
	if err != nil {
		return empty, err
	}
	if d.GetMetadata().GetId() != a.GetId() || d.GetMetadata().GetParentId() != p.Project || d.GetStatus().GetState() != compute.DiskStatus_READY || d.GetStatus().GetSourceImageId() != p.ImageID || d.GetSpec().GetSourceImageId() != p.ImageID || d.GetStatus().GetReadWriteAttachment() != q.Ref || len(d.GetStatus().GetReadOnlyAttachments()) != 0 || d.GetStatus().GetSizeBytes() != p.DiskGiB<<30 {
		return empty, appdir.ErrUnauthorized
	}
	subnet, err := v.subnets.Get(ctx, &vpc.GetSubnetRequest{Id: p.Subnet})
	if err != nil {
		return empty, err
	}
	group, err := v.groups.Get(ctx, &vpc.GetSecurityGroupRequest{Id: p.SecurityGroup})
	if err != nil {
		return empty, err
	}
	if subnet.GetMetadata().GetId() != p.Subnet || subnet.GetMetadata().GetParentId() != p.Project || subnet.GetSpec().GetNetworkId() != v.profile.NetworkID || group.GetMetadata().GetId() != p.SecurityGroup || group.GetMetadata().GetParentId() != p.Project || group.GetSpec().GetNetworkId() != v.profile.NetworkID || group.GetStatus().GetState() != vpc.SecurityGroupStatus_READY {
		return empty, appdir.ErrUnauthorized
	}
	var rules []*vpc.SecurityRule
	pages := 0
	token := ""
	seen := map[string]bool{}
	ids := map[string]bool{}
	for {
		pages++
		if pages > 1000 {
			return empty, errors.New("network policy exceeds page bound")
		}
		page, err := v.rules.List(ctx, &vpc.ListSecurityRulesRequest{ParentId: p.SecurityGroup, PageSize: 100, PageToken: token})
		if err != nil {
			return empty, err
		}
		if page == nil {
			return empty, errors.New("missing network policy page")
		}
		for _, r := range page.GetItems() {
			rid := r.GetMetadata().GetId()
			if rid == "" || ids[rid] || r.GetMetadata().GetParentId() != p.SecurityGroup {
				return empty, appdir.ErrUnauthorized
			}
			ids[rid] = true
			rules = append(rules, r)
			if len(rules) > 10000 {
				return empty, errors.New("network policy exceeds rule bound")
			}
		}
		token = page.GetNextPageToken()
		if token == "" {
			break
		}
		if seen[token] || len(rules) > 10000 {
			return empty, errors.New("incomplete network policy pagination")
		}
		seen[token] = true
	}
	digest, err := NetworkPolicyDigest(rules)
	if err != nil {
		return empty, err
	}
	if digest != v.profile.NetworkPolicySHA256 {
		return empty, appdir.ErrUnauthorized
	}
	return appdir.HostIdentity{Ref: q.Ref, Profile: id, Placement: placement, PrivateHost: route}, nil
}

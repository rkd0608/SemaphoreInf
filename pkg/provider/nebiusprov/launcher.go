package nebiusprov

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"

	"github.com/nebius/gosdk/conn"
	common "github.com/nebius/gosdk/proto/nebius/common/v1"
	compute "github.com/nebius/gosdk/proto/nebius/compute/v1"
	"github.com/nebius/gosdk/serviceerror"
	computesdk "github.com/nebius/gosdk/services/nebius/compute/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/provider/scratch"
)

const (
	clusterLabel    = "semaphore-cluster"
	allocationLabel = "semaphore-allocation"
	childDisk       = "disk"
	listPageSize    = 100
)

// Launcher creates and observes one Nebius profile's workers through the Compute API.
type Launcher struct {
	profile   Profile
	instances computesdk.InstanceService
	disks     computesdk.DiskService
	launchKey []byte
	supply    *supplyObserver
}

var (
	_ appdir.PreparedRevisionProvider = (*Launcher)(nil)
	_ appdir.ProfiledProvider         = (*Launcher)(nil)
	_ appdir.Inspector                = (*Launcher)(nil)
	_ appdir.ChildInventory           = (*Launcher)(nil)
	_ appdir.PreparedPlacementChecker = (*Launcher)(nil)
	_ appdir.NamedProvider            = (*Launcher)(nil)
	_ appdir.GPUProfiled              = (*Launcher)(nil)
	_ appdir.CreateObserver           = (*Launcher)(nil)
)

// NewLauncher validates the profile. launchKey derives each allocation's launch credential and
// must be the same key the API's identity verifier holds.
func NewLauncher(profile Profile, instances computesdk.InstanceService, disks computesdk.DiskService, launchKey []byte) (*Launcher, error) {
	if err := profile.Validate(); err != nil {
		return nil, err
	}
	if instances == nil || disks == nil || len(launchKey) < 32 {
		return nil, errors.New("nebius launcher requires Compute services and a 32-byte launch key")
	}
	return &Launcher{profile: profile, instances: instances, disks: disks, launchKey: append([]byte(nil), launchKey...)}, nil
}

// ProviderName is the platform's name for this provider (ADR-104).
func (l *Launcher) ProviderName() string { return "nebius" }

// ProfileGPU is the accelerator every VM of the profile provides.
func (l *Launcher) ProfileGPU() appspec.GPU { return l.profile.GPU }

// LaunchProfile is recorded with each intent.
func (l *Launcher) LaunchProfile() (profile, placement string) {
	return l.profile.id(), l.profile.placement()
}

// PreparedWorkerCapabilities: VM isolation, a pinned image, a verified launch credential, and a
// public address that admits only the gateways (no private network shared with AWS).
func (l *Launcher) PreparedWorkerCapabilities() appdir.PreparedWorkerCapabilities {
	caps := appdir.PreparedWorkerCapabilities{
		VMIsolation: true, GatewayOnlyIngress: true, InstanceIdentity: true, CustomImages: true,
		UDPIngress: l.profile.ICEUDPPort != 0,
	}
	if l.profile.Billing != nil {
		caps.Billing = *l.profile.Billing
	}
	return caps
}

// CheckPreparedPlacement narrows the shared checks to this profile's accelerator: the
// revision must match it exactly, so a GPU revision is admitted only on the GPU profile that
// provides that type and count, and a CPU profile still refuses every GPU revision (R7).
func (l *Launcher) CheckPreparedPlacement(spec appspec.Spec) error {
	if !spec.AllowsGPU(l.profile.GPU) {
		return fmt.Errorf("%w: Nebius GPU type and count must match the selected profile", appdir.ErrPlacementUnavailable)
	}
	return nil
}

// Create refuses unprepared requests: Nebius workers run prepared organization revisions only.
func (l *Launcher) Create(context.Context, appdir.CreateRequest) (appdir.CreateResult, error) {
	return appdir.CreateResult{}, fmt.Errorf("%w: the Nebius launcher runs prepared organization revisions only", appdir.ProviderInvalidProfile)
}

func (l *Launcher) labels(cluster, allocation string) map[string]string {
	return map[string]string{clusterLabel: cluster, allocationLabel: allocation}
}

// CreatePreparedRevision launches one VM named after the allocation. Names are unique in a
// project, so a repeated or retried create finds the existing VM instead of making a second.
// It returns as soon as Nebius accepts the request; reconciliation observes the outcome.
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
	if req.CacheVolume != nil {
		return appdir.CreateResult{}, fmt.Errorf("%w: %w: organization cache volumes are unavailable", appdir.ProviderInvalidProfile, appdir.ErrPlacementUnavailable)
	}
	script, err := l.UserData(req.AllocationID)
	if err != nil {
		return appdir.CreateResult{}, fmt.Errorf("%w: %w", appdir.ProviderInvalidProfile, err)
	}
	disk, err := l.profile.ScratchPlan(spec)
	if err != nil {
		return appdir.CreateResult{}, fmt.Errorf("%w: %w", appdir.ProviderInvalidProfile, err)
	}
	logScratchPlan(ctx, req.AllocationID, disk)
	p, labels := l.profile, l.labels(req.Cluster, req.AllocationID)
	op, err := l.instances.Create(ctx, &compute.CreateInstanceRequest{
		Metadata: &common.ResourceMetadata{ParentId: p.Project, Name: req.AllocationID, Labels: labels},
		Spec: &compute.InstanceSpec{
			ServiceAccountId: p.ServiceAccountID,
			Resources:        &compute.ResourcesSpec{Platform: p.Platform, Size: &compute.ResourcesSpec_Preset{Preset: p.Preset}},
			BootDisk: &compute.AttachedDiskSpec{
				AttachMode: compute.AttachedDiskSpec_READ_WRITE,
				Type: &compute.AttachedDiskSpec_ManagedDisk{ManagedDisk: &compute.ManagedDisk{
					Name: req.AllocationID + "-boot", Labels: labels,
					Spec: p.bootDiskSpec(disk.SizeGiB),
				}},
			},
			NetworkInterfaces: []*compute.NetworkInterfaceSpec{{
				Name: "eth0", SubnetId: p.Subnet, IpAddress: &compute.IPAddress{},
				PublicIpAddress: requestedPublicIP(p),
				SecurityGroups:  []*compute.SecurityGroup{{Id: p.SecurityGroup}},
			}},
			CloudInitUserData: script,
		},
	}, conn.WithIdempotencyKey(createKey(req.AllocationID)))
	if err == nil {
		return appdir.CreateResult{Ref: op.ResourceID(), Operation: op.ID()}, nil
	}
	if detailOf[*serviceerror.ResourceAlreadyExists](err) || status.Code(err) == codes.AlreadyExists {
		// The allocation's VM exists: an earlier create committed. Return its identity.
		existing, getErr := l.instances.GetByName(ctx, &common.GetByNameRequest{ParentId: p.Project, Name: req.AllocationID})
		if getErr == nil && existing.GetMetadata().GetLabels()[allocationLabel] == req.AllocationID {
			return appdir.CreateResult{Ref: existing.GetMetadata().GetId()}, nil
		}
		return appdir.CreateResult{}, fmt.Errorf("nebius create: name taken but not confirmed: %w", errors.Join(err, getErr))
	}
	slog.WarnContext(ctx, "nebius worker create failed", "allocation", req.AllocationID, "error", err)
	return appdir.CreateResult{}, classifyCreate(err)
}

// logScratchPlan records the boot disk a start gets. A plan that does not fit is a warning,
// not a refusal: its requirement includes estimated image and cache sizes.
func logScratchPlan(ctx context.Context, allocation string, plan scratch.Plan) {
	attrs := []any{"allocation", allocation, "kind", plan.Kind, "size_gib", plan.SizeGiB,
		"required_gib", plan.RequiredGiB, "throughput_mibps", plan.ThroughputMiBps}
	if !plan.Fits {
		slog.WarnContext(ctx, "nebius boot disk is capped below the revision's estimated need", attrs...)
		return
	}
	slog.InfoContext(ctx, "nebius scratch plan", attrs...)
}

func detailOf[T serviceerror.Detail](err error) bool {
	var se *serviceerror.Error
	if !errors.As(err, &se) {
		return false
	}
	for _, d := range se.Details {
		if _, ok := d.(T); ok {
			return true
		}
	}
	return false
}

// classifyCreate maps definite refusals to typed failures (ADR-087); anything else is ambiguous.
func classifyCreate(err error) error {
	switch {
	case detailOf[*serviceerror.NotEnoughResources](err):
		return fmt.Errorf("%w: %w", appdir.ProviderCapacityUnavailable, err)
	case detailOf[*serviceerror.QuotaFailure](err):
		return fmt.Errorf("%w: %w", appdir.ProviderQuotaExceeded, err)
	case detailOf[*serviceerror.BadRequest](err), detailOf[*serviceerror.ResourceNotFound](err):
		return fmt.Errorf("%w: %w", appdir.ProviderInvalidProfile, err)
	}
	switch status.Code(err) {
	case codes.ResourceExhausted:
		return fmt.Errorf("%w: %w", appdir.ProviderCapacityUnavailable, err)
	case codes.InvalidArgument, codes.FailedPrecondition, codes.NotFound, codes.OutOfRange:
		return fmt.Errorf("%w: %w", appdir.ProviderInvalidProfile, err)
	case codes.PermissionDenied:
		return fmt.Errorf("%w: %w", appdir.ProviderCreatePermissionDenied, err)
	case codes.Unauthenticated:
		return fmt.Errorf("%w: %w", appdir.ProviderCreateRejected, err)
	}
	return fmt.Errorf("nebius create outcome unknown: %w", err)
}

var phases = map[compute.InstanceStatus_InstanceState]string{
	compute.InstanceStatus_UNSPECIFIED: appdir.PhasePending,
	compute.InstanceStatus_CREATING:    appdir.PhasePending,
	compute.InstanceStatus_STARTING:    appdir.PhasePending,
	compute.InstanceStatus_UPDATING:    appdir.PhaseRunning,
	compute.InstanceStatus_RUNNING:     appdir.PhaseRunning,
	compute.InstanceStatus_STOPPING:    appdir.PhaseStopping,
	compute.InstanceStatus_STOPPED:     appdir.PhaseStopped,
	compute.InstanceStatus_DELETING:    appdir.PhaseStopping,
	// A failed VM still exists and still owns its disk: not terminal.
	compute.InstanceStatus_ERROR: appdir.PhaseStopped,
}

func (l *Launcher) resource(i *compute.Instance) appdir.ProviderResource {
	var subnet string
	var groups []string
	for _, nic := range i.GetSpec().GetNetworkInterfaces() {
		subnet = nic.GetSubnetId()
		for _, g := range nic.GetSecurityGroups() {
			groups = append(groups, g.GetId())
		}
	}
	sort.Strings(groups)
	res := i.GetSpec().GetResources()
	private := l.profile.Private
	for _, nic := range i.GetSpec().GetNetworkInterfaces() {
		if nic.GetPublicIpAddress() != nil {
			private = false
		}
	}
	for _, nic := range i.GetStatus().GetNetworkInterfaces() {
		if nic.GetPublicIpAddress().GetAddress() != "" {
			private = false
		}
	}
	phase, known := phases[i.GetStatus().GetState()]
	if !known {
		phase = appdir.PhasePending
	}
	return appdir.ProviderResource{
		AllocationID: i.GetMetadata().GetLabels()[allocationLabel],
		Ref:          i.GetMetadata().GetId(),
		Running:      phase == appdir.PhaseRunning,
		Phase:        phase,
		Profile:      profileID(res.GetPlatform(), res.GetPreset(), subnet, profileNetworkGroups(strings.Join(groups, ","), l.profile.WorkerPath, private)),
		Placement:    i.GetMetadata().GetParentId() + "/" + l.profile.Region + "/" + subnet,
	}
}

func profileNetworkGroups(groups, path string, private bool) string {
	if path == "link" {
		groups += "|link"
	}
	if private {
		groups += "|private"
	}
	return groups
}
func requestedPublicIP(p Profile) *compute.PublicIPAddress {
	if p.Private {
		return nil
	}
	return &compute.PublicIPAddress{}
}

// List returns every VM in the project carrying the cluster label, across all pages.
func (l *Launcher) List(ctx context.Context, cluster string) ([]appdir.ProviderResource, error) {
	var out []appdir.ProviderResource
	for i, err := range l.instances.Filter(ctx, &compute.ListInstancesRequest{ParentId: l.profile.Project, PageSize: listPageSize}) {
		if err != nil {
			return nil, fmt.Errorf("nebius list: %w", err)
		}
		// Ownership is rechecked here, whatever the listing returned.
		if i.GetMetadata().GetLabels()[clusterLabel] == cluster && i.GetMetadata().GetParentId() == l.profile.Project {
			out = append(out, l.resource(i))
		}
	}
	return out, nil
}

func notFound(err error) bool {
	return status.Code(err) == codes.NotFound || detailOf[*serviceerror.ResourceNotFound](err)
}

// InspectRef reads one VM by ID. A deleted VM is gone: not found is authoritative absence.
func (l *Launcher) InspectRef(ctx context.Context, ref string) (appdir.ProviderResource, bool, error) {
	if !nebiusID.MatchString(ref) {
		return appdir.ProviderResource{}, false, errors.New("invalid Nebius instance reference")
	}
	i, err := l.instances.Get(ctx, &compute.GetInstanceRequest{Id: ref})
	if notFound(err) {
		return appdir.ProviderResource{}, false, nil
	}
	if err != nil {
		return appdir.ProviderResource{}, false, fmt.Errorf("nebius inspect: %w", err)
	}
	if i.GetMetadata().GetParentId() != l.profile.Project {
		return appdir.ProviderResource{}, false, errors.New("nebius inspect: the VM belongs to another project")
	}
	return l.resource(i), true, nil
}

// InspectAllocation reads the allocation's VM by its unique name.
func (l *Launcher) InspectAllocation(ctx context.Context, cluster, allocationID string) ([]appdir.ProviderResource, error) {
	if !safeID.MatchString(allocationID) {
		return nil, errors.New("invalid allocation ID")
	}
	i, err := l.instances.GetByName(ctx, &common.GetByNameRequest{ParentId: l.profile.Project, Name: allocationID})
	if notFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("nebius inspect allocation: %w", err)
	}
	labels := i.GetMetadata().GetLabels()
	if labels[clusterLabel] != cluster || labels[allocationLabel] != allocationID {
		return nil, nil // a VM of that name that we did not tag is not ours
	}
	return []appdir.ProviderResource{l.resource(i)}, nil
}

// Terminate deletes the VM; its managed boot disk goes with it. Idempotent.
func (l *Launcher) Terminate(ctx context.Context, ref string) error {
	if !nebiusID.MatchString(ref) {
		return errors.New("invalid Nebius instance reference")
	}
	if _, err := l.instances.Delete(ctx, &compute.DeleteInstanceRequest{Id: ref}); err != nil && !notFound(err) {
		return fmt.Errorf("nebius terminate: %w", err)
	}
	return nil
}

// CreateConcluded reports whether the recorded create operation finished and whether it
// produced a resource. Nebius's read surface cannot observe an instance while its create
// operation is pending, so the operation is the only authoritative in-flight evidence.
// Conclusion anchors on FinishedAt: live records show successful operations with an empty
// status object, so Done()'s Status()!=nil heuristic is not reliable here.
func (l *Launcher) CreateConcluded(ctx context.Context, operation string) (concluded, created bool, err error) {
	if !nebiusID.MatchString(operation) {
		return false, false, errors.New("invalid Nebius operation reference")
	}
	op, err := l.instances.GetOperation(ctx, &common.GetOperationRequest{Id: operation})
	if err != nil {
		return false, false, fmt.Errorf("nebius create operation %s: %w", operation, err)
	}
	if op == nil {
		return false, false, fmt.Errorf("nebius create operation %s: empty operation", operation)
	}
	if op.FinishedAt() == nil {
		return false, false, nil
	}
	return true, op.Successful(), nil
}

// ExpectedChildren: the managed boot disk, deleted with the VM, but checked so nothing lingers.
func (l *Launcher) ExpectedChildren() []string { return []string{childDisk} }

// InspectChildren lists disks carrying the allocation's labels.
func (l *Launcher) InspectChildren(ctx context.Context, cluster, allocationID string) ([]appdir.ChildResource, error) {
	var out []appdir.ChildResource
	for d, err := range l.disks.Filter(ctx, &compute.ListDisksRequest{ParentId: l.profile.Project, PageSize: listPageSize}) {
		if err != nil {
			return nil, fmt.Errorf("nebius list disks: %w", err)
		}
		labels := d.GetMetadata().GetLabels()
		if labels[clusterLabel] != cluster || labels[allocationLabel] != allocationID {
			continue
		}
		st := d.GetStatus()
		out = append(out, appdir.ChildResource{
			Kind: childDisk, Ref: d.GetMetadata().GetId(), State: st.GetState().String(),
			Gone:      st.GetState() == compute.DiskStatus_DELETING,
			Deletable: st.GetReadWriteAttachment() == "" && len(st.GetReadOnlyAttachments()) == 0 && st.GetState() != compute.DiskStatus_DELETING,
		})
	}
	return out, nil
}

// DeleteChild deletes a detached disk. Idempotent.
func (l *Launcher) DeleteChild(ctx context.Context, child appdir.ChildResource) error {
	if child.Kind != childDisk || !nebiusID.MatchString(child.Ref) {
		return errors.New("invalid Nebius child resource")
	}
	if _, err := l.disks.Delete(ctx, &compute.DeleteDiskRequest{Id: child.Ref}); err != nil && !notFound(err) {
		return fmt.Errorf("nebius delete disk: %w", err)
	}
	return nil
}

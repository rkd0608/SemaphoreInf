package nebiusprov

import (
	"context"
	"fmt"
	"net"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nebius/gosdk"
	"github.com/nebius/gosdk/conn"
	common "github.com/nebius/gosdk/proto/nebius/common/v1"
	compute "github.com/nebius/gosdk/proto/nebius/compute/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/provider/internal/conformance"
)

// nebiusFake is Nebius's recorded fake for the conformance kit (ADR-104): an in-process gRPC
// server speaking the Compute API's protobuf messages, which the real SDK and adapter call. It
// models project-unique names, idempotency keys, label ownership, paging, DELETING, managed
// boot disks deleted with their VM, typed service errors and NotFound after deletion.
type nebiusFake struct {
	compute.UnimplementedInstanceServiceServer
	t        *testing.T
	mu       sync.Mutex
	seq      int
	insts    map[string]*compute.Instance
	keys     map[string]*common.Operation
	refused  map[string]error // an idempotency key replays its refusal
	disks    map[string]*compute.Disk
	faults   map[conformance.Fault]bool
	paged    bool
	slow     map[string]bool
	creates  int
	launcher *Launcher
	sdk      *gosdk.SDK
}

type diskServer struct {
	compute.UnimplementedDiskServiceServer
	f *nebiusFake
}

const fakeProject = "project-e00fixture"

var fakeLaunchKey = []byte(strings.Repeat("k", 32))

func fakeProfile() Profile {
	return Profile{
		Project: fakeProject, Region: "eu-north1", Subnet: "vpcsubnet-e00fixture", SecurityGroup: "vpcsecuritygroup-e00gw",
		Platform: "cpu-d3", Preset: "2vcpu-8gb", ImageID: "computeimage-e00worker", DiskGiB: 40,
		ControlURL: "https://api.example.test", AgentPath: "/opt/semaphore/sema-app", AgentSHA256: strings.Repeat("a", 64),
		AppPort: 18080, IngressPort: 18443, ICEUDPPort: 18500,
	}
}

func preparedRequest(t *testing.T) appdir.CreateRequest {
	t.Helper()
	spec, err := os.ReadFile("../../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	return appdir.CreateRequest{
		AllocationID: "cluster-a-0123456789abcdef", Cluster: "cluster-a", App: "echo", Spec: spec,
		Organization: "org_1", Revision: "rev_1", ArtifactSHA256: strings.Repeat("b", 64),
		ResolvedImage: &appspec.ResolvedImage{Reference: "python@sha256:" + strings.Repeat("c", 64)},
	}
}

func newNebiusFake(t *testing.T) *nebiusFake {
	t.Helper()
	f := &nebiusFake{
		t: t, insts: map[string]*compute.Instance{}, keys: map[string]*common.Operation{},
		disks: map[string]*compute.Disk{}, faults: map[conformance.Fault]bool{}, slow: map[string]bool{}, refused: map[string]error{},
	}
	server := grpc.NewServer()
	compute.RegisterInstanceServiceServer(server, f)
	compute.RegisterDiskServiceServer(server, diskServer{f: f})
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = server.Serve(lis) }()
	t.Cleanup(server.Stop)
	f.sdk, err = gosdk.New(t.Context(),
		gosdk.WithResolvers(conn.NewConstantResolver(conn.Address(lis.Addr().String()))),
		gosdk.WithDialOptions(grpc.WithTransportCredentials(insecure.NewCredentials())),
		gosdk.WithCredentials(gosdk.NoCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.sdk.Close() })
	svc := f.sdk.Services().Compute().V1()
	if f.launcher, err = NewLauncher(fakeProfile(), svc.Instance(), svc.Disk(), fakeLaunchKey); err != nil {
		t.Fatal(err)
	}
	return f
}

// Fixture interface.

func (f *nebiusFake) Adapter() conformance.Machine  { return f.launcher }
func (f *nebiusFake) Request() appdir.CreateRequest { return preparedRequest(f.t) }
func (f *nebiusFake) UnknownRef() string            { return "computeinstance-e00unknown" }
func (f *nebiusFake) DetachedChildren() bool        { return false }

func (f *nebiusFake) Inject(fault conformance.Fault) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if fault == conformance.PagedListing {
		f.paged = true
		return
	}
	f.faults[fault] = true
}

func (f *nebiusFake) take(fault conformance.Fault) bool {
	armed := f.faults[fault]
	delete(f.faults, fault)
	return armed
}

func (f *nebiusFake) Machines() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, i := range f.insts {
		if i.GetMetadata().GetLabels()[allocationLabel] != "foreign" {
			n++
		}
	}
	return n
}

func (f *nebiusFake) AddForeign() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.add("foreign-b", map[string]string{clusterLabel: "cluster-b", allocationLabel: "foreign"})
	f.add("untagged", map[string]string{})
}

func (f *nebiusFake) Settle() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for id := range f.slow {
		f.remove(id)
	}
	f.slow = map[string]bool{}
}

// Server side.

func serviceError(code codes.Code, detail *common.ServiceError) error {
	st, err := status.New(code, detail.GetCode()).WithDetails(detail)
	if err != nil {
		return status.Error(codes.Internal, err.Error())
	}
	return st.Err()
}

func notFoundError(id string) error {
	return serviceError(codes.NotFound, &common.ServiceError{
		Service: "compute", Code: "NotFound",
		Details: &common.ServiceError_ResourceNotFound{ResourceNotFound: &common.ResourceNotFound{ResourceId: id}},
	})
}

func (f *nebiusFake) add(name string, labels map[string]string) *compute.Instance {
	f.seq++
	id := fmt.Sprintf("computeinstance-e00%06d", f.seq)
	p := fakeProfile()
	i := &compute.Instance{
		Metadata: &common.ResourceMetadata{Id: id, ParentId: fakeProject, Name: name, Labels: labels, CreatedAt: timestamppb.Now()},
		Spec: &compute.InstanceSpec{
			Resources: &compute.ResourcesSpec{Platform: p.Platform, Size: &compute.ResourcesSpec_Preset{Preset: p.Preset}},
			NetworkInterfaces: []*compute.NetworkInterfaceSpec{{
				Name: "eth0", SubnetId: p.Subnet,
				SecurityGroups: []*compute.SecurityGroup{{Id: p.SecurityGroup}},
			}},
		},
		Status: &compute.InstanceStatus{State: compute.InstanceStatus_RUNNING, NetworkInterfaces: []*compute.NetworkInterfaceStatus{{
			Name: "eth0", IpAddress: &compute.IPAddressStatus{Address: fmt.Sprintf("10.0.0.%d/32", f.seq)},
			PublicIpAddress: &compute.PublicIPAddressStatus{Address: fmt.Sprintf("203.0.113.%d/32", f.seq)},
		}}},
	}
	f.insts[id] = i
	return i
}

func (f *nebiusFake) remove(id string) {
	delete(f.insts, id)
	for did, d := range f.disks {
		if d.GetStatus().GetReadWriteAttachment() == id {
			delete(f.disks, did) // managed boot disks are deleted with their VM
		}
	}
}

func (f *nebiusFake) op(resource string) *common.Operation {
	f.seq++
	return &common.Operation{Id: fmt.Sprintf("computeoperation-e00%06d", f.seq), CreatedAt: timestamppb.Now(), ResourceId: resource}
}

func idempotencyKey(ctx context.Context) string {
	md, _ := metadata.FromIncomingContext(ctx)
	if keys := md.Get(conn.IdempotencyKeyHeader); len(keys) == 1 {
		return keys[0]
	}
	return ""
}

func (f *nebiusFake) Create(ctx context.Context, req *compute.CreateInstanceRequest) (*common.Operation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	refusals := map[conformance.Fault]*common.ServiceError{
		conformance.RefuseCapacity: {
			Service: "compute", Code: "NotEnoughResources",
			Details: &common.ServiceError_NotEnoughResources{NotEnoughResources: &common.NotEnoughResources{}},
		},
		conformance.RefuseQuota: {
			Service: "compute", Code: "QuotaFailure",
			Details: &common.ServiceError_QuotaFailure{QuotaFailure: &common.QuotaFailure{}},
		},
		conformance.RefuseInvalidProfile: {
			Service: "compute", Code: "BadRequest",
			Details: &common.ServiceError_BadRequest{BadRequest: &common.BadRequest{}},
		},
	}
	key := idempotencyKey(ctx)
	if err, ok := f.refused[key]; ok && key != "" {
		return nil, err
	}
	for fault, detail := range refusals {
		if f.take(fault) {
			code := codes.ResourceExhausted
			if fault == conformance.RefuseInvalidProfile {
				code = codes.InvalidArgument
			}
			err := serviceError(code, detail)
			f.refused[key] = err
			return nil, err
		}
	}
	if prior, ok := f.keys[key]; ok && key != "" {
		return proto.Clone(prior).(*common.Operation), nil
	}
	md, spec := req.GetMetadata(), req.GetSpec()
	if md.GetParentId() != fakeProject || md.GetName() == "" || spec.GetResources().GetPreset() == "" ||
		spec.GetBootDisk().GetManagedDisk().GetSpec().GetSourceImageId() == "" || spec.GetCloudInitUserData() == "" {
		return nil, status.Error(codes.InvalidArgument, "incomplete instance request")
	}
	for _, i := range f.insts {
		if i.GetMetadata().GetName() == md.GetName() {
			return nil, serviceError(codes.AlreadyExists, &common.ServiceError{
				Service: "compute", Code: "AlreadyExists",
				Details: &common.ServiceError_ResourceAlreadyExists{ResourceAlreadyExists: &common.ResourceAlreadyExists{ResourceId: i.GetMetadata().GetId()}},
			})
		}
	}
	f.creates++
	i := f.add(md.GetName(), md.GetLabels())
	i.Spec = proto.Clone(spec).(*compute.InstanceSpec)
	managed := spec.GetBootDisk().GetManagedDisk()
	f.seq++
	diskID := fmt.Sprintf("computedisk-e00%06d", f.seq)
	f.disks[diskID] = &compute.Disk{
		Metadata: &common.ResourceMetadata{Id: diskID, ParentId: fakeProject, Name: managed.GetName(), Labels: managed.GetLabels()},
		Status:   &compute.DiskStatus{State: compute.DiskStatus_READY, ReadWriteAttachment: i.GetMetadata().GetId()},
	}
	op := f.op(i.GetMetadata().GetId())
	f.keys[key] = op
	if f.take(conformance.LostCreateReply) {
		// The provider committed; the reply never arrives (not a retriable status).
		return nil, status.Error(codes.DataLoss, "connection reset after commit")
	}
	return op, nil
}

func (f *nebiusFake) Get(_ context.Context, req *compute.GetInstanceRequest) (*compute.Instance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	i, ok := f.insts[req.GetId()]
	if !ok {
		return nil, notFoundError(req.GetId())
	}
	return proto.Clone(i).(*compute.Instance), nil
}

func (f *nebiusFake) GetByName(_ context.Context, req *common.GetByNameRequest) (*compute.Instance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, i := range f.insts {
		if i.GetMetadata().GetParentId() == req.GetParentId() && i.GetMetadata().GetName() == req.GetName() {
			return proto.Clone(i).(*compute.Instance), nil
		}
	}
	return nil, notFoundError(req.GetName())
}

func (f *nebiusFake) List(_ context.Context, req *compute.ListInstancesRequest) (*compute.ListInstancesResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ids := make([]string, 0, len(f.insts))
	for id, i := range f.insts {
		if i.GetMetadata().GetParentId() == req.GetParentId() {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	items := make([]*compute.Instance, len(ids))
	for n, id := range ids {
		items[n] = proto.Clone(f.insts[id]).(*compute.Instance)
	}
	if !f.paged {
		return &compute.ListInstancesResponse{Items: items}, nil
	}
	// Paged: an empty first page, then one VM per page.
	page := 0
	if t := req.GetPageToken(); t != "" {
		page, _ = strconv.Atoi(strings.TrimPrefix(t, "page-"))
	}
	next := func(n int) string {
		if n > len(items) {
			return ""
		}
		return "page-" + strconv.Itoa(n)
	}
	if page == 0 {
		return &compute.ListInstancesResponse{NextPageToken: next(1)}, nil
	}
	if page > len(items) {
		return &compute.ListInstancesResponse{}, nil
	}
	return &compute.ListInstancesResponse{Items: items[page-1 : page], NextPageToken: next(page + 1)}, nil
}

func (f *nebiusFake) Delete(_ context.Context, req *compute.DeleteInstanceRequest) (*common.Operation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	i, ok := f.insts[req.GetId()]
	if !ok {
		return nil, notFoundError(req.GetId())
	}
	if f.take(conformance.SlowTermination) || f.slow[req.GetId()] {
		i.Status.State, f.slow[req.GetId()] = compute.InstanceStatus_DELETING, true
	} else {
		f.remove(req.GetId())
	}
	return f.op(req.GetId()), nil
}

func (d diskServer) List(_ context.Context, req *compute.ListDisksRequest) (*compute.ListDisksResponse, error) {
	d.f.mu.Lock()
	defer d.f.mu.Unlock()
	var items []*compute.Disk
	for _, disk := range d.f.disks {
		if disk.GetMetadata().GetParentId() == req.GetParentId() {
			items = append(items, proto.Clone(disk).(*compute.Disk))
		}
	}
	return &compute.ListDisksResponse{Items: items}, nil
}

func (d diskServer) Delete(_ context.Context, req *compute.DeleteDiskRequest) (*common.Operation, error) {
	d.f.mu.Lock()
	defer d.f.mu.Unlock()
	disk, ok := d.f.disks[req.GetId()]
	if !ok {
		return nil, notFoundError(req.GetId())
	}
	if disk.GetStatus().GetReadWriteAttachment() != "" {
		return nil, status.Error(codes.FailedPrecondition, "disk is attached")
	}
	delete(d.f.disks, req.GetId())
	return d.f.op(req.GetId()), nil
}

// The Nebius adapter against the provider conformance kit.
func TestNebiusPassesTheConformanceKit(t *testing.T) {
	conformance.Run(t, func(t *testing.T) conformance.Fixture { return newNebiusFake(t) })
}

// nebiusIdentity is the identity half: the API's verifier reads the fake's VMs through the SDK.
type nebiusIdentity struct {
	f        *nebiusFake
	verifier *IdentityVerifier
	q        appdir.WorkerChallenge
	route    appdir.WorkerRoute
}

func newNebiusIdentity(t *testing.T) *nebiusIdentity {
	f := newNebiusFake(t)
	req := preparedRequest(t)
	got, err := f.launcher.CreatePreparedRevision(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	v, err := NewIdentityVerifier(fakeProfile(), f.sdk.Services().Compute().V1().Instance(), fakeLaunchKey)
	if err != nil {
		t.Fatal(err)
	}
	profile, _ := f.launcher.LaunchProfile()
	f.mu.Lock()
	public := f.insts[got.Ref].GetStatus().GetNetworkInterfaces()[0].GetPublicIpAddress().GetAddress()
	f.mu.Unlock()
	return &nebiusIdentity{
		f: f, verifier: v,
		q: appdir.WorkerChallenge{
			Allocation: req.AllocationID, ProviderRef: got.Ref, Nonce: "challenge", PublicKey: "fixture-key",
			ExpiresAt: time.Now().Add(time.Minute), ProfileID: profile,
		},
		route: appdir.WorkerRoute{Host: strings.TrimSuffix(public, "/32"), IngressPort: 18443, ICEUDPPort: 18500, Public: true},
	}
}

func (id *nebiusIdentity) Verifier() interface {
	VerifyWorker(context.Context, appdir.WorkerChallenge, string) (appdir.WorkerRoute, error)
} {
	return id.verifier
}
func (id *nebiusIdentity) Challenge() appdir.WorkerChallenge { return id.q }
func (id *nebiusIdentity) Route() appdir.WorkerRoute         { return id.route }
func (id *nebiusIdentity) Prove(q appdir.WorkerChallenge) string {
	return ProveChallenge(LaunchCredential(fakeLaunchKey, q.Allocation), q)
}

func (id *nebiusIdentity) ProveOther(q appdir.WorkerChallenge) string {
	return ProveChallenge(LaunchCredential(fakeLaunchKey, "cluster-a-another-allocation"), q)
}

func TestNebiusIdentityPassesTheConformanceKit(t *testing.T) {
	conformance.CheckIdentity(t, newNebiusIdentity(t))
}

func protoClone[T proto.Message](m T) T { return proto.Clone(m).(T) }

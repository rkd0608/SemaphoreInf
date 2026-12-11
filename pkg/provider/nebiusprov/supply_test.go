package nebiusprov

import (
	"context"
	"testing"

	capacity "github.com/nebius/gosdk/proto/nebius/capacity/v1"
	common "github.com/nebius/gosdk/proto/nebius/common/v1"
	compute "github.com/nebius/gosdk/proto/nebius/compute/v1"
	iam "github.com/nebius/gosdk/proto/nebius/iam/v2"
	quotas "github.com/nebius/gosdk/proto/nebius/quotas/v1"
	capacitysdk "github.com/nebius/gosdk/services/nebius/capacity/v1"
	computesdk "github.com/nebius/gosdk/services/nebius/compute/v1"
	iamsdk "github.com/nebius/gosdk/services/nebius/iam/v2"
	quotassdk "github.com/nebius/gosdk/services/nebius/quotas/v1"
	"github.com/semaphoreinf/platform/pkg/provisioning"
	"google.golang.org/grpc"
)

type imageReader struct {
	computesdk.ImageService
	p Profile
}

func (r imageReader) Get(context.Context, *compute.GetImageRequest, ...grpc.CallOption) (*compute.Image, error) {
	return &compute.Image{Metadata: &common.ResourceMetadata{Id: r.p.ImageID, ParentId: r.p.Project}, Status: &compute.ImageStatus{State: compute.ImageStatus_READY}}, nil
}

type projectReader struct {
	iamsdk.ProjectService
	p      Profile
	tenant string
	denied bool
}

func (r projectReader) Get(context.Context, *iam.GetProjectRequest, ...grpc.CallOption) (*iam.Project, error) {
	state := iam.ProjectStatus_ACTIVE
	if r.denied {
		state = iam.ProjectStatus_PARKED
	}
	return &iam.Project{Metadata: &common.ResourceMetadata{Id: r.p.Project, ParentId: r.tenant}, Status: &iam.ProjectStatus{ProjectState: state}}, nil
}

type quotaReader struct {
	quotassdk.QuotaAllowanceService
	limit uint64
}

func (r quotaReader) GetByName(_ context.Context, q *quotas.GetByNameRequest, _ ...grpc.CallOption) (*quotas.QuotaAllowance, error) {
	return &quotas.QuotaAllowance{Metadata: &common.ResourceMetadata{Name: q.Name, ParentId: q.ParentId}, Spec: &quotas.QuotaAllowanceSpec{Region: q.Region, Limit: &r.limit}, Status: &quotas.QuotaAllowanceStatus{State: quotas.QuotaAllowanceStatus_STATE_ACTIVE}}, nil
}

type adviceReader struct {
	capacitysdk.ResourceAdviceService
	p      Profile
	repeat bool
}

func (r adviceReader) List(_ context.Context, q *capacity.ListResourceAdviceRequest, _ ...grpc.CallOption) (*capacity.ListResourceAdviceResponse, error) {
	if r.repeat {
		return &capacity.ListResourceAdviceResponse{NextPageToken: "repeated"}, nil
	}
	return &capacity.ListResourceAdviceResponse{Items: []*capacity.ResourceAdvice{{Spec: &capacity.ResourceAdviceSpec{Region: r.p.Region, ResourceDetails: &capacity.ResourceAdviceSpec_ComputeInstance{ComputeInstance: &capacity.ComputeInstanceDetails{Platform: r.p.Platform, Preset: &capacity.ComputeInstanceDetails_Preset{Name: r.p.Preset}}}}}}}, nil
}
func TestNebiusSupplyRefusesSuspensionZeroQuotaAndRepeatedAdvice(t *testing.T) {
	for _, tc := range []struct {
		name           string
		denied, repeat bool
		limit          uint64
		ready          bool
	}{{"eligible", false, false, 2, true}, {"parked", true, false, 2, false}, {"zero quota", false, false, 0, false}, {"broken pagination", false, true, 2, false}} {
		t.Run(tc.name, func(t *testing.T) {
			p := fakeProfile()
			p.Supply = SupplyConfig{Tenant: "tenant-e00fixture", Quotas: []QuotaRequirement{{Name: "compute.instance.count", Units: 1}}}
			l := &Launcher{profile: p}
			l.WithSupply(imageReader{p: p}, adviceReader{p: p, repeat: tc.repeat}, quotaReader{limit: tc.limit}, projectReader{p: p, tenant: p.Supply.Tenant, denied: tc.denied})
			f, err := l.ObserveSupply(t.Context())
			ready := err == nil && f.Account == provisioning.Ready && f.Image == provisioning.Ready && f.Quota == provisioning.Ready && f.Offered == provisioning.Ready && f.AvailableMachines > 0
			if ready != tc.ready {
				t.Fatalf("facts %+v err=%v", f, err)
			}
		})
	}
}

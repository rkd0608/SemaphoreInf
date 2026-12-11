package nebiusprov

import (
	"context"
	"errors"
	"math"
	"regexp"

	capacity "github.com/nebius/gosdk/proto/nebius/capacity/v1"
	compute "github.com/nebius/gosdk/proto/nebius/compute/v1"
	iam "github.com/nebius/gosdk/proto/nebius/iam/v2"
	quotas "github.com/nebius/gosdk/proto/nebius/quotas/v1"
	capacitysdk "github.com/nebius/gosdk/services/nebius/capacity/v1"
	computesdk "github.com/nebius/gosdk/services/nebius/compute/v1"
	iamsdk "github.com/nebius/gosdk/services/nebius/iam/v2"
	quotassdk "github.com/nebius/gosdk/services/nebius/quotas/v1"
	"github.com/semaphoreinf/platform/pkg/provisioning"
)

// QuotaRequirement identifies an operator-reviewed regional quota and units per worker.
// Names differ by platform and account; no guessed quota name becomes an authorization.
type QuotaRequirement struct {
	Name  string `json:"name"`
	Units uint64 `json:"units"`
}
type SupplyConfig struct {
	Tenant string             `json:"tenant"`
	Quotas []QuotaRequirement `json:"quotas"`
}

func (c SupplyConfig) Validate() error {
	if !nebiusID.MatchString(c.Tenant) || len(c.Quotas) < 1 || len(c.Quotas) > 16 {
		return errors.New("Nebius supply requires tenant and 1-16 reviewed quota requirements")
	}
	seen := map[string]bool{}
	for _, q := range c.Quotas {
		if !regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,127}$`).MatchString(q.Name) || q.Units == 0 || q.Units > 1<<50 || seen[q.Name] {
			return errors.New("invalid Nebius quota requirement")
		}
		seen[q.Name] = true
	}
	return nil
}

type supplyObserver struct {
	projects iamsdk.ProjectService
	profile  Profile
	config   SupplyConfig
	images   computesdk.ImageService
	advice   capacitysdk.ResourceAdviceService
	quotas   quotassdk.QuotaAllowanceService
}

// WithSupply connects read-only services without making a provider call. Missing configuration
// stays unknown and cannot silently fall back to create-and-see for production GPU workers.
func (l *Launcher) WithSupply(images computesdk.ImageService, advice capacitysdk.ResourceAdviceService, quotas quotassdk.QuotaAllowanceService, projects iamsdk.ProjectService) *Launcher {
	l.supply = &supplyObserver{profile: l.profile, config: l.profile.Supply, images: images, advice: advice, quotas: quotas, projects: projects}
	return l
}
func (l *Launcher) ObserveSupply(ctx context.Context) (provisioning.Facts, error) {
	unknown := provisioning.Facts{Account: provisioning.Unknown, Image: provisioning.Unknown, Quota: provisioning.Unknown, Offered: provisioning.Unknown}
	if l.supply == nil || l.supply.config.Validate() != nil {
		return unknown, errors.New("Nebius supply not configured")
	}
	return l.supply.observe(ctx)
}
func (o *supplyObserver) observe(ctx context.Context) (provisioning.Facts, error) {
	f := provisioning.Facts{Account: provisioning.Unknown, Image: provisioning.Unknown, Quota: provisioning.Unknown, Offered: provisioning.Unknown}
	if o.images == nil || o.advice == nil || o.quotas == nil || o.projects == nil {
		return f, errors.New("Nebius read services required")
	}
	project, err := o.projects.Get(ctx, &iam.GetProjectRequest{Id: o.profile.Project})
	if err != nil {
		return f, err
	}
	if project.GetMetadata().GetId() != o.profile.Project || project.GetMetadata().GetParentId() != o.config.Tenant || project.GetStatus().GetProjectState() != iam.ProjectStatus_ACTIVE {
		f.Account = provisioning.Denied
		return f, nil
	}
	image, err := o.images.Get(ctx, &compute.GetImageRequest{Id: o.profile.ImageID})
	if err != nil {
		return f, err
	}
	f.Image = provisioning.Denied
	if image.GetMetadata().GetId() == o.profile.ImageID && image.GetMetadata().GetParentId() == o.profile.Project && image.GetStatus().GetState() == compute.ImageStatus_READY {
		f.Image = provisioning.Ready
	}
	remaining := uint64(math.MaxInt64)
	for _, req := range o.config.Quotas {
		for _, parent := range []string{o.config.Tenant, o.profile.Project} {
			q, err := o.quotas.GetByName(ctx, &quotas.GetByNameRequest{ParentId: parent, Name: req.Name, Region: o.profile.Region})
			if err != nil {
				return f, err
			}
			if q.GetMetadata().GetName() != req.Name || q.GetMetadata().GetParentId() != parent || q.GetSpec().GetRegion() != o.profile.Region || q.GetStatus().GetState() != quotas.QuotaAllowanceStatus_STATE_ACTIVE || q.GetSpec() == nil {
				f.Quota = provisioning.Denied
				return f, nil
			}
			if q.GetSpec().Limit == nil {
				if parent == o.profile.Project {
					continue
				}
				return f, errors.New("Nebius tenant quota limit unknown")
			}
			left := uint64(0)
			if q.GetSpec().GetLimit() > q.GetStatus().GetUsage() {
				left = (q.GetSpec().GetLimit() - q.GetStatus().GetUsage()) / req.Units
			}
			remaining = min(remaining, left)
		}
	}
	f.Quota = provisioning.Ready
	f.AvailableMachines = int64(min(remaining, uint64(math.MaxInt64)))
	seen := map[string]bool{}
	token := ""
	matched := false
	for page := 0; ; page++ {
		if page >= 100 {
			return f, errors.New("Nebius advice page bound")
		}
		r, err := o.advice.List(ctx, &capacity.ListResourceAdviceRequest{ParentId: o.config.Tenant, PageSize: 100, PageToken: token})
		if err != nil {
			return f, err
		}
		if len(r.GetItems()) > 100 {
			return f, errors.New("Nebius advice item bound")
		}
		for _, a := range r.GetItems() {
			s := a.GetSpec()
			c := s.GetComputeInstance()
			if s.GetRegion() == o.profile.Region && c.GetPlatform() == o.profile.Platform && c.GetPreset().GetName() == o.profile.Preset {
				matched = true
			}
		}
		token = r.GetNextPageToken()
		if token == "" {
			break
		}
		if seen[token] {
			return f, errors.New("repeated Nebius advice cursor")
		}
		seen[token] = true
	}
	f.Account = provisioning.Ready
	f.Offered = provisioning.Denied
	if matched {
		f.Offered = provisioning.Ready
	}
	return f, nil
}

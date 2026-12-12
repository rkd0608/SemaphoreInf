package crusoeprov

import (
	"context"
	"errors"
	"math"
	"net/url"
	"regexp"
	"strings"

	"github.com/semaphoreinf/platform/pkg/provisioning"
)

var product = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,127}$`)
var location = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// MachineType describes the whole VM, never an application's GPU allocation.
// Pointers distinguish a missing fact from an explicitly reported zero.
type MachineType struct {
	Product  string `json:"product_name"`
	GPUType  string `json:"gpu_type"`
	GPUs     *Count `json:"num_gpu"`
	CPUCores *Count `json:"cpu_cores"`
	MemoryGB *Count `json:"memory_gb"`
	DiskGB   *Count `json:"disk_gb"`
}

func (c *Client) MachineTypes(ctx context.Context, project string) ([]MachineType, error) {
	if !uuid.MatchString(project) {
		return nil, errors.New("invalid Crusoe project")
	}
	var r struct {
		Items []MachineType `json:"items"`
	}
	if err := c.Call(ctx, "GET", "/v1/projects/"+project+"/compute/vms/types", nil, nil, &r); err != nil {
		return nil, err
	}
	if r.Items == nil || len(r.Items) > 4096 {
		return nil, errors.New("Crusoe type inventory missing or exceeds bound")
	}
	seen := map[string]bool{}
	for _, m := range r.Items {
		if !product.MatchString(m.Product) || seen[m.Product] {
			return nil, errors.New("Crusoe type identity invalid or repeated")
		}
		seen[m.Product] = true
	}
	return r.Items, nil
}

type Capacity struct {
	Product  string `json:"type"`
	Location string `json:"location"`
	// Quantity may be capped at one by the API. It is not exact fleet inventory.
	Quantity  *Count `json:"quantity"`
	Slices    *Count `json:"num_slices"`
	QuotaType string `json:"quota_type"`
}

// Capacities uses fixed filters and refuses out-of-scope/conflicting rows. The
// live API repeats identical product/location facts; collapse those, never sum
// quantities or select the most permissive result. The endpoint has no cursor.
func (c *Client) Capacities(ctx context.Context, machine, zone string) ([]Capacity, error) {
	if !product.MatchString(machine) || (zone != "" && !location.MatchString(zone)) {
		return nil, errors.New("invalid Crusoe capacity scope")
	}
	query := url.Values{"product_name": {machine}}
	if zone != "" {
		query.Set("location", zone)
	}
	var r struct {
		Items []Capacity `json:"items"`
	}
	if err := c.Call(ctx, "GET", "/v1/capacities", query, nil, &r); err != nil {
		return nil, err
	}
	if r.Items == nil || len(r.Items) > 4096 {
		return nil, errors.New("Crusoe capacity inventory missing or exceeds bound")
	}
	seen := map[string]Capacity{}
	out := []Capacity{}
	for _, row := range r.Items {
		if row.Product != machine || !location.MatchString(row.Location) || (zone != "" && row.Location != zone) || row.Quantity == nil || *row.Quantity > math.MaxUint32 || (row.Slices != nil && *row.Slices > math.MaxUint32) {
			return nil, errors.New("Crusoe capacity facts incomplete or out of scope")
		}
		if previous, ok := seen[row.Location]; ok {
			slicesEqual := previous.Slices == nil && row.Slices == nil || previous.Slices != nil && row.Slices != nil && *previous.Slices == *row.Slices
			if *previous.Quantity != *row.Quantity || previous.QuotaType != row.QuotaType || !slicesEqual {
				return nil, errors.New("Crusoe capacity facts conflict")
			}
			continue
		}
		seen[row.Location] = row
		out = append(out, row)
	}
	return out, nil
}

// HostTarget pins provider facts; it does not rewrite or stand in for an app spec.
type HostTarget struct {
	Organization string `json:"organization"`
	Project      string `json:"project"`
	Location     string `json:"location"`
	Product      string `json:"product"`
	GPUType      string `json:"gpu_type"`
	GPUs         int64  `json:"gpus"`
}

func (t HostTarget) Validate() error {
	if !uuid.MatchString(t.Organization) || !uuid.MatchString(t.Project) || !location.MatchString(t.Location) || !product.MatchString(t.Product) || len(t.GPUType) == 0 || len(t.GPUType) > 128 || strings.TrimSpace(t.GPUType) != t.GPUType || strings.ContainsAny(t.GPUType, "\x00\r\n\t") || t.GPUs < 1 || t.GPUs > 16 {
		return errors.New("Crusoe host target requires exact project, location, product and supported GPU shape")
	}
	return nil
}

type SupplyReport struct {
	Facts               provisioning.Facts `json:"facts"`
	Target              HostTarget         `json:"target"`
	QuotaType           string             `json:"quota_type,omitempty"`
	SlicesPerMachine    int64              `json:"slices_per_machine"`
	QuotaHeadroomSlices int64              `json:"quota_headroom_slices"`
}

type SupplyObserver struct {
	client *Client
	target HostTarget
}

func NewSupplyObserver(c *Client, target HostTarget) (*SupplyObserver, error) {
	if c == nil {
		return nil, errors.New("Crusoe client is required")
	}
	if err := target.Validate(); err != nil {
		return nil, err
	}
	return &SupplyObserver{c, target}, nil
}

func (o *SupplyObserver) ObserveSupply(ctx context.Context) (provisioning.Facts, error) {
	r, err := o.InspectSupply(ctx)
	return r.Facts, err
}

// InspectSupply deliberately leaves Image unknown. Neither a mutable image name
// nor successful account access proves the boot image of an enrolled machine.
// This observer cannot authorize a launch through the shared readiness gate.
func (o *SupplyObserver) InspectSupply(ctx context.Context) (SupplyReport, error) {
	r := SupplyReport{Target: o.target, Facts: provisioning.Facts{Account: provisioning.Unknown, Image: provisioning.Unknown, Quota: provisioning.Unknown, Offered: provisioning.Unknown, Capacity: provisioning.Unknown}}
	projects, err := o.client.Projects(ctx, o.target.Organization)
	if err != nil {
		return r, err
	}
	r.Facts.Account = provisioning.Denied
	for _, p := range projects {
		if p.ID == o.target.Project {
			r.Facts.Account = provisioning.Ready
		}
	}
	if r.Facts.Account != provisioning.Ready {
		return r, nil
	}
	types, err := o.client.MachineTypes(ctx, o.target.Project)
	if err != nil {
		return r, err
	}
	r.Facts.Offered = provisioning.Denied
	for _, m := range types {
		if m.Product != o.target.Product {
			continue
		}
		if m.GPUs == nil || m.CPUCores == nil || m.MemoryGB == nil || m.DiskGB == nil {
			return r, errors.New("Crusoe machine shape incomplete")
		}
		if int64(*m.GPUs) == o.target.GPUs && m.GPUType == o.target.GPUType && *m.CPUCores > 0 && *m.MemoryGB > 0 && *m.DiskGB > 0 {
			r.Facts.Offered = provisioning.Ready
		}
	}
	if r.Facts.Offered != provisioning.Ready {
		return r, nil
	}
	rows, err := o.client.Capacities(ctx, o.target.Product, o.target.Location)
	if err != nil {
		return r, err
	}
	if len(rows) == 0 {
		return r, nil
	} // Missing quota mapping/stock is unknown, not permission.
	row := rows[0] // exact product+location, duplicate locations refused above
	r.Facts.Capacity = provisioning.Denied
	if *row.Quantity > 0 {
		r.Facts.Capacity = provisioning.Ready
	}
	if row.QuotaType == "" || row.Slices == nil || *row.Slices == 0 {
		return r, nil
	}
	quotas, err := o.client.ProjectQuotas(ctx, o.target.Project)
	if err != nil {
		return r, err
	}
	for _, q := range quotas {
		if q.Type != row.QuotaType {
			continue
		}
		headroom, err := q.Headroom()
		if err != nil {
			return r, err
		}
		r.QuotaType, r.SlicesPerMachine, r.QuotaHeadroomSlices = row.QuotaType, int64(*row.Slices), headroom
		r.Facts.Quota = provisioning.Ready
		r.Facts.AvailableMachines = headroom / int64(*row.Slices)
	}
	return r, nil
}

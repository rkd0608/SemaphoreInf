package crusoeprov

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/netip"
	"regexp"
	"strings"
	"time"
)

var operationID = regexp.MustCompile(`(?i)^[a-f0-9]{8}(-[a-f0-9]{4}){3}-[a-f0-9]{12}$`)

type VMNetwork struct {
	ID      string  `json:"id"`
	Network string  `json:"network"`
	Subnet  string  `json:"subnet"`
	Type    string  `json:"interface_type"`
	IPs     []VMIPs `json:"ips"`
}
type VMIPs struct {
	Private *struct {
		Address string `json:"address"`
	} `json:"private_ipv4"`
	Public *struct{ Address, ID, Type string } `json:"public_ipv4"`
}

func (ip *VMIPs) UnmarshalJSON(raw []byte) error {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return errors.New("invalid Crusoe address facts")
	}
	if _, ok := fields["private_ipv4"]; !ok {
		return errors.New("Crusoe private address fact missing")
	}
	if _, ok := fields["public_ipv4"]; !ok {
		return errors.New("Crusoe public address absence not observed")
	}
	for k := range fields {
		if k != "private_ipv4" && k != "public_ipv4" {
			return errors.New("unsupported Crusoe address family or facts")
		}
	}
	type wire VMIPs
	return json.Unmarshal(raw, (*wire)(ip))
}

type AttachedDisk struct {
	ID         string `json:"id"`
	Location   string `json:"location"`
	Attachment string `json:"attachment_type"`
	Mode       string `json:"mode"`
	Size       string `json:"size"`
}
type VMDetail struct {
	VM
	Networks []VMNetwork    `json:"network_interfaces"`
	Disks    []AttachedDisk `json:"disks"`
}

// VMDetail returns only independently project-scoped facts. A missing VM is an
// error here: it cannot conclude that an asynchronous create or its children are absent.
func (c *Client) VMDetail(ctx context.Context, project, id string) (VMDetail, error) {
	if !uuid.MatchString(project) || !uuid.MatchString(id) {
		return VMDetail{}, errors.New("invalid Crusoe VM scope")
	}
	var v VMDetail
	if err := c.Call(ctx, "GET", "/v1/projects/"+project+"/compute/vms/instances/"+id, nil, nil, &v); err != nil {
		return VMDetail{}, err
	}
	if v.ID != id || v.ProjectID != project || !product.MatchString(v.Type) || !location.MatchString(v.Location) || v.Networks == nil || len(v.Networks) > 8 || v.Disks == nil || len(v.Disks) > 32 {
		return VMDetail{}, errors.New("Crusoe VM detail incomplete or out of scope")
	}
	seen := map[string]bool{}
	for _, d := range v.Disks {
		if !uuid.MatchString(d.ID) || d.Location != v.Location || seen[d.ID] || (d.Attachment != "os" && d.Attachment != "data") || (d.Mode != "read-only" && d.Mode != "read-write") || d.Size == "" {
			return VMDetail{}, errors.New("Crusoe attached disk facts incomplete or repeated")
		}
		seen[d.ID] = true
	}
	return v, nil
}

// PrivateIPv4 checks observed NIC facts only. It cannot prove firewall/egress
// policy or provider support for private creation, which require separate readback.
func (v VMDetail) PrivateIPv4(network, subnet string) (string, error) {
	if !uuid.MatchString(network) || !uuid.MatchString(subnet) || len(v.Networks) != 1 {
		return "", errors.New("Crusoe VM requires one pinned private NIC")
	}
	n := v.Networks[0]
	if !uuid.MatchString(n.ID) || n.Network != network || n.Subnet != subnet || n.Type != "ethernet" || len(n.IPs) != 1 {
		return "", errors.New("Crusoe VM network differs from profile")
	}
	ip := n.IPs[0]
	if ip.Private == nil || ip.Public != nil {
		return "", errors.New("Crusoe VM private-only address facts missing or public")
	}
	a, err := netip.ParseAddr(ip.Private.Address)
	if err != nil || !a.Is4() || !a.IsPrivate() {
		return "", errors.New("Crusoe VM has no valid private IPv4")
	}
	return a.String(), nil
}

// Template intentionally retains hashes instead of startup/shutdown text. Provider
// read permission can expose bootstrap credentials; raw scripts never enter diagnostics.
type Template struct {
	ID, Project, Product, Location, Subnet, TransportPartition string
	ImageName, CustomImageName                                 string
	StartupSHA256, ShutdownSHA256                              string
	PublicIPType                                               string
	DiskCount, SharedVolumeCount                               *int
}

func (c *Client) Template(ctx context.Context, project, id string) (Template, error) {
	if !uuid.MatchString(project) || !uuid.MatchString(id) {
		return Template{}, errors.New("invalid Crusoe template scope")
	}
	var r struct {
		ID        string     `json:"id"`
		Project   string     `json:"project_id"`
		Product   string     `json:"type"`
		Location  string     `json:"location"`
		Subnet    string     `json:"subnet_id"`
		Partition string     `json:"transport_partition_id"`
		Image     string     `json:"image_name"`
		Custom    string     `json:"custom_image_name"`
		Startup   *string    `json:"startup_script"`
		Shutdown  *string    `json:"shutdown_script"`
		PublicIP  string     `json:"public_ip_address_type"`
		Disks     []struct{} `json:"disks"`
		Shared    []string   `json:"shared_volume_attachments"`
	}
	if err := c.Call(ctx, "GET", "/v1/projects/"+project+"/compute/instance-templates/"+id, nil, nil, &r); err != nil {
		return Template{}, err
	}
	if r.ID != id || r.Project != project || !product.MatchString(r.Product) || len(r.Disks) > 32 || len(r.Shared) > 32 {
		return Template{}, errors.New("Crusoe template facts incomplete or out of scope")
	}
	hash := func(s *string) string {
		if s == nil {
			return ""
		}
		sum := sha256.Sum256([]byte(*s))
		return hex.EncodeToString(sum[:])
	}
	count := func(present bool, n int) *int {
		if !present {
			return nil
		}
		return &n
	}
	return Template{ID: r.ID, Project: r.Project, Product: r.Product, Location: r.Location, Subnet: r.Subnet, TransportPartition: r.Partition, ImageName: r.Image, CustomImageName: r.Custom, StartupSHA256: hash(r.Startup), ShutdownSHA256: hash(r.Shutdown), PublicIPType: r.PublicIP, DiskCount: count(r.Disks != nil, len(r.Disks)), SharedVolumeCount: count(r.Shared != nil, len(r.Shared))}, nil
}

// VMOperation does not infer absence or successful machine creation from operation
// state. Terminal operations still require complete independent VM/child inventory.
type VMOperation struct {
	ID          string    `json:"operation_id"`
	State       string    `json:"state"`
	StartedAt   time.Time `json:"started_at"`
	CompletedAt string    `json:"completed_at"`
}

func (c *Client) VMOperation(ctx context.Context, project, id string) (VMOperation, error) {
	if !uuid.MatchString(project) || !operationID.MatchString(id) {
		return VMOperation{}, errors.New("invalid Crusoe operation scope")
	}
	var r VMOperation
	if err := c.Call(ctx, "GET", "/v1/projects/"+project+"/compute/vms/instances/operations/"+id, nil, nil, &r); err != nil {
		return VMOperation{}, err
	}
	if err := checkOperation(r, id); err != nil {
		return VMOperation{}, err
	}
	return r, nil
}

// checkOperation validates an operation's identity, state and timing, whether read back or
// returned by a create or delete.
func checkOperation(r VMOperation, id string) error {
	if !strings.EqualFold(r.ID, id) || r.StartedAt.IsZero() {
		return errors.New("Crusoe operation identity incomplete or mismatched")
	}
	switch r.State {
	case "IN_PROGRESS":
		if r.CompletedAt != "" {
			return errors.New("Crusoe pending operation has inconsistent completion")
		}
	case "SUCCEEDED", "FAILED":
		completed, err := time.Parse(time.RFC3339, r.CompletedAt)
		if err != nil || completed.Before(r.StartedAt) {
			return errors.New("Crusoe terminal operation has invalid completion")
		}
	default:
		return errors.New("Crusoe operation state is unknown")
	}
	return nil
}

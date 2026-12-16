package crusoeprov

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/provisioning"
)

// HostProfile is one reviewed Crusoe whole-machine shape for a shared-host pool (ADR-138,
// Plan 35 H4, Plan 38 M5). The machine is the unit: an 8-GPU VM is one host, never a
// fraction of one.
type HostProfile struct {
	Target HostTarget `json:"target"`
	// AppGPUType is the GPU type apps request (appspec), e.g. "H100"; Target.GPUType is
	// Crusoe's own label, e.g. "H100-SXM-80GB".
	AppGPUType string `json:"app_gpu_type"`
	// CustomImage is the custom image's immutable ID. A name or name:tag is mutable and is
	// refused; even the ID does not prove what booted, which ValidateLaunch's proof must.
	CustomImage string `json:"custom_image"`
	Network     string `json:"network"`
	Subnet      string `json:"subnet"`
	// IBPartition is the InfiniBand partition for -ib products; empty for none.
	IBPartition string `json:"ib_partition,omitempty"`
	// SSHPublicKey is required by the API. Its private half is an operator break-glass
	// key; the host agent does not use SSH.
	SSHPublicKey string `json:"ssh_public_key"`
}

var (
	sshKey   = regexp.MustCompile(`^ssh-ed25519 [A-Za-z0-9+/=]{40,200}( [A-Za-z0-9@._-]{1,64})?$`)
	hostName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,57}$`)
)

const maxStartupScript = 48 << 10

func (p HostProfile) Validate() error {
	if err := p.Target.Validate(); err != nil {
		return err
	}
	if p.AppGPUType == "" || len(p.AppGPUType) > 64 || strings.TrimSpace(p.AppGPUType) != p.AppGPUType || strings.ContainsAny(p.AppGPUType, "\x00\r\n\t") {
		return errors.New("Crusoe host profile requires the app GPU type")
	}
	if !uuid.MatchString(p.CustomImage) || !uuid.MatchString(p.Network) || !uuid.MatchString(p.Subnet) || (p.IBPartition != "" && !uuid.MatchString(p.IBPartition)) {
		return errors.New("Crusoe host profile requires immutable image, network and subnet IDs")
	}
	if !sshKey.MatchString(p.SSHPublicKey) {
		return errors.New("Crusoe host profile requires one ed25519 public key")
	}
	return nil
}

// Identity is the pool's physical profile and placement. The profile digest covers every
// field, so any change is a different profile and never matches an existing host.
func (p HostProfile) Identity() (string, string) {
	raw, _ := json.Marshal(p)
	sum := sha256.Sum256(raw)
	return "crusoe:" + hex.EncodeToString(sum[:]), p.Target.Location
}

// HostVMName is the only ownership mark a Crusoe VM can carry: the v1 create request has no
// labels. It is derived from the durable host ID, so a retry finds the VM it already made.
func HostVMName(hostID string) string {
	if !hostName.MatchString(hostID) {
		return ""
	}
	return "sema-" + hostID
}

// HostAdapter implements appdir.HostMachineAdapter for Crusoe. Nothing registers it: under
// ADR-138 the provider stays disabled until boot-image provenance and private networking are
// proven live, and ValidateLaunch refuses without an image proof.
type HostAdapter struct {
	client     *Client
	profile    HostProfile
	supply     *SupplyObserver
	startup    func(appdir.WorkerHost) (string, error)
	imageProof func(context.Context) error
}

// NewHostAdapter takes the host bootstrap builder and an optional boot-image proof. With no
// proof every launch is refused.
func NewHostAdapter(c *Client, p HostProfile, startup func(appdir.WorkerHost) (string, error), imageProof func(context.Context) error) (*HostAdapter, error) {
	if c == nil || startup == nil {
		return nil, errors.New("Crusoe host adapter requires a client and a startup builder")
	}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	supply, err := NewSupplyObserver(c, p.Target)
	if err != nil {
		return nil, err
	}
	return &HostAdapter{client: c, profile: p, supply: supply, startup: startup, imageProof: imageProof}, nil
}

func (a *HostAdapter) matches(s appdir.HostSpec) error {
	profile, placement := a.profile.Identity()
	if s.Provider != "crusoe" || s.Profile != profile || s.Placement != placement || s.GPUType != a.profile.AppGPUType || int64(s.GPUs) != a.profile.Target.GPUs || HostVMName(s.ID) == "" {
		return errors.New("Crusoe host spec differs from the adapter's whole-machine profile")
	}
	return nil
}

// ValidateLaunch requires fresh facts: the account and exact machine shape, provider quota
// for one whole VM, stock not denied, and a passing boot-image proof.
func (a *HostAdapter) ValidateLaunch(ctx context.Context, s appdir.HostSpec) error {
	if err := a.matches(s); err != nil {
		return err
	}
	if a.imageProof == nil {
		return errors.New("Crusoe boot-image provenance is unproven (ADR-138); launch refused")
	}
	r, err := a.supply.InspectSupply(ctx)
	if err != nil {
		return err
	}
	f := r.Facts
	if f.Account != provisioning.Ready || f.Offered != provisioning.Ready || f.Quota != provisioning.Ready || f.AvailableMachines < 1 || f.Capacity == provisioning.Denied {
		return errors.New("Crusoe supply not ready for one whole machine")
	}
	if err := a.imageProof(ctx); err != nil {
		return errors.New("Crusoe boot-image proof failed; launch refused")
	}
	return nil
}

type vmCreate struct {
	Name           string       `json:"name"`
	Type           string       `json:"type"`
	Location       string       `json:"location"`
	CustomImage    string       `json:"custom_image"`
	SSHPublicKey   string       `json:"ssh_public_key"`
	StartupScript  string       `json:"startup_script"`
	Networks       []vmCreateIF `json:"network_interfaces"`
	ChannelAdapter []vmCreateIB `json:"host_channel_adapters,omitempty"`
}

// vmCreateIF names only network and subnet. The create asks for no public address; whether
// Crusoe then attaches one is read back, and a public VM is never adopted.
type vmCreateIF struct {
	Network string `json:"network"`
	Subnet  string `json:"subnet"`
}
type vmCreateIB struct {
	Partition string `json:"ib_partition_id"`
}

// CreateHost runs only after the durable issued marker (state unknown). It first reads the
// complete VM inventory: a VM already carrying this host's name is adopted by ObserveHost,
// never created twice. A transport error or 5xx does not mean nothing was created.
func (a *HostAdapter) CreateHost(ctx context.Context, h appdir.WorkerHost) (appdir.HostMachineReceipt, error) {
	if err := a.matches(h.Spec); err != nil {
		return appdir.HostMachineReceipt{}, err
	}
	if h.State != "unknown" {
		return appdir.HostMachineReceipt{}, errors.New("Crusoe create requires the durable issued marker")
	}
	if a.imageProof == nil {
		return appdir.HostMachineReceipt{}, errors.New("Crusoe boot-image provenance is unproven (ADR-138); create refused")
	}
	named, err := a.named(ctx, h)
	if err != nil {
		return appdir.HostMachineReceipt{}, err
	}
	if len(named) > 0 {
		return appdir.HostMachineReceipt{}, nil
	}
	script, err := a.startup(h)
	if err != nil {
		return appdir.HostMachineReceipt{}, errors.New("Crusoe host startup script could not be built")
	}
	if script == "" || len(script) > maxStartupScript || strings.ContainsRune(script, 0) {
		return appdir.HostMachineReceipt{}, errors.New("Crusoe startup script empty or over bound")
	}
	req := vmCreate{Name: HostVMName(h.Spec.ID), Type: a.profile.Target.Product, Location: a.profile.Target.Location, CustomImage: a.profile.CustomImage, SSHPublicKey: a.profile.SSHPublicKey, StartupScript: script, Networks: []vmCreateIF{{a.profile.Network, a.profile.Subnet}}}
	if a.profile.IBPartition != "" {
		req.ChannelAdapter = []vmCreateIB{{a.profile.IBPartition}}
	}
	var resp struct {
		Operation VMOperation `json:"operation"`
	}
	if err := a.client.Call(ctx, "POST", "/v1/projects/"+a.profile.Target.Project+"/compute/vms/instances", nil, req, &resp); err != nil {
		return appdir.HostMachineReceipt{}, err
	}
	if !operationID.MatchString(resp.Operation.ID) {
		return appdir.HostMachineReceipt{}, errors.New("Crusoe create returned no operation; reconcile by name")
	}
	if err := checkOperation(resp.Operation, resp.Operation.ID); err != nil {
		return appdir.HostMachineReceipt{Operation: resp.Operation.ID}, err
	}
	return appdir.HostMachineReceipt{Operation: resp.Operation.ID}, nil
}

// named returns every VM in the complete project inventory carrying this host's name.
func (a *HostAdapter) named(ctx context.Context, h appdir.WorkerHost) ([]VM, error) {
	vms, err := a.client.VMs(ctx, a.profile.Target.Project)
	if err != nil {
		return nil, err
	}
	name := HostVMName(h.Spec.ID)
	var out []VM
	for _, v := range vms {
		if v.Name == name {
			out = append(out, v)
		}
	}
	return out, nil
}

// ObserveHost adopts exactly one VM with this host's name, the profile's product and
// location, and one private-only NIC on the profile's subnet. No VM while the create is still
// in progress is unknown, not absent; a failed create with no VM is an error.
func (a *HostAdapter) ObserveHost(ctx context.Context, h appdir.WorkerHost) ([]appdir.HostMachineResource, error) {
	if err := a.matches(h.Spec); err != nil {
		return nil, err
	}
	named, err := a.named(ctx, h)
	if err != nil {
		return nil, err
	}
	switch len(named) {
	case 0:
		if h.Operation == "" {
			return []appdir.HostMachineResource{}, nil
		}
		op, err := a.client.VMOperation(ctx, a.profile.Target.Project, strings.ToLower(h.Operation))
		if err != nil {
			return nil, err
		}
		if op.State == "FAILED" {
			return nil, errors.New("Crusoe create failed and no VM carries the host's name")
		}
		return []appdir.HostMachineResource{}, nil
	case 1:
	default:
		return nil, errors.New("several Crusoe VMs carry one host's name")
	}
	v, err := a.owned(ctx, h, named[0].ID)
	if err != nil {
		return nil, err
	}
	if v.State != "STATE_RUNNING" {
		return []appdir.HostMachineResource{}, nil // still booting, stopped or going: not created
	}
	if _, err := v.PrivateIPv4(a.profile.Network, a.profile.Subnet); err != nil {
		return nil, fmt.Errorf("Crusoe VM refused, terminate it by name: %w", err)
	}
	profile, placement := a.profile.Identity()
	return []appdir.HostMachineResource{{Host: h.Spec.ID, Ref: v.ID, Profile: profile, Placement: placement}}, nil
}

// owned reads one VM and requires it to be this host's: name, project, product and location.
func (a *HostAdapter) owned(ctx context.Context, h appdir.WorkerHost, id string) (VMDetail, error) {
	v, err := a.client.VMDetail(ctx, a.profile.Target.Project, id)
	if err != nil {
		return VMDetail{}, err
	}
	if v.Name != HostVMName(h.Spec.ID) || v.Type != a.profile.Target.Product || v.Location != a.profile.Target.Location {
		return VMDetail{}, errors.New("Crusoe VM is not this host's machine")
	}
	return v, nil
}

// ErrHostGone means the complete inventory holds no VM for the host.
var ErrHostGone = errors.New("Crusoe host VM is gone")

// TerminateHost deletes the host's own VM and returns the delete operation. It refuses a VM
// that is not exactly this host's, or that carries any disk beyond its boot disk: an unknown
// child is left for an operator, never deleted with it.
//
// A host never bound to a VM (one refused for a public address, say) is found by its name. A
// VM that is gone from the complete inventory, under its reference and its name, is
// ErrHostGone: a lost delete reply is retried safely.
func (a *HostAdapter) TerminateHost(ctx context.Context, h appdir.WorkerHost) (string, error) {
	if err := a.matches(h.Spec); err != nil {
		return "", err
	}
	if h.Ref != "" && !uuid.MatchString(h.Ref) {
		return "", errors.New("Crusoe host VM reference is invalid")
	}
	named, err := a.named(ctx, h)
	if err != nil {
		return "", err
	}
	ref := h.Ref
	switch {
	case len(named) > 1:
		return "", errors.New("several Crusoe VMs carry one host's name; left for an operator")
	case len(named) == 1 && ref != "" && named[0].ID != ref:
		return "", errors.New("Crusoe VM under the host's name differs from its reference")
	case len(named) == 1:
		ref = named[0].ID
	case ref == "":
		return "", ErrHostGone
	}
	v, err := a.owned(ctx, h, ref)
	var api *APIError
	if errors.As(err, &api) && api.Status == 404 && len(named) == 0 {
		return "", ErrHostGone
	}
	if err != nil {
		return "", err
	}
	if len(v.Disks) != 1 || v.Disks[0].Attachment != "os" {
		return "", errors.New("Crusoe VM carries disks beyond its boot disk; left for an operator")
	}
	var resp struct {
		Operation VMOperation `json:"operation"`
	}
	if err := a.client.Call(ctx, "DELETE", "/v1/projects/"+a.profile.Target.Project+"/compute/vms/instances/"+ref, nil, nil, &resp); err != nil {
		return "", err
	}
	if !operationID.MatchString(resp.Operation.ID) {
		return "", errors.New("Crusoe delete returned no operation; reconcile by inventory")
	}
	return resp.Operation.ID, checkOperation(resp.Operation, resp.Operation.ID)
}

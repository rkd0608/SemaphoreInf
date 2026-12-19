// Package nebiusprov runs prepared organization revisions on Nebius AI Cloud Compute VMs
// (ADR-088, ADR-100, ADR-104). Workers join the AWS control plane over public HTTPS and are
// reached by the gateways on their public address, whose security group admits only the
// gateways, under allocation-bound mutual TLS.
package nebiusprov

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/provider/scratch"
)

// Profile is one Nebius worker placement: project, region, subnet, VM preset, pinned image and
// the security group that admits only the gateways.
type Profile struct {
	// Private requests no public IP and is supported only by the outbound link path.
	Private       bool   `json:"private,omitempty"`
	WorkerPath    string `json:"worker_path,omitempty"`
	Project       string `json:"project"`
	Region        string `json:"region"`
	Subnet        string `json:"subnet"`
	SecurityGroup string `json:"security_group"`
	Platform      string `json:"platform"`
	Preset        string `json:"preset"`
	// ImageID pins the exact boot image; an image family could change under a revision.
	ImageID string `json:"image_id"`
	DiskGiB int64  `json:"disk_gib"`
	// DiskType is the boot disk type (boot_disk.go); empty means Network SSD.
	DiskType string `json:"disk_type,omitempty"`
	// Scratch is the scratch-tier capability (ADR-153, boot_disk.go): DiskGiB is the floor and
	// an NVMe-backed boot disk grows per 93 GiB unit for a revision that needs more.
	Scratch scratch.Config `json:"scratch,omitzero"`
	// ServiceAccountID, when set, is attached to the VM. It plays no part in enrollment.
	ServiceAccountID string                  `json:"service_account_id,omitempty"`
	GPU              appspec.GPU             `json:"gpu"`
	Supply           SupplyConfig            `json:"supply,omitempty"`
	GPUProfilePath   string                  `json:"gpu_profile_path,omitempty"`
	GPUProfileSHA256 string                  `json:"gpu_profile_sha256,omitempty"`
	Billing          *appdir.ProviderBilling `json:"billing,omitempty"`
	// ControlURL is the HTTPS control-plane API the worker enrolls with.
	ControlURL string `json:"control_url"`
	// AgentPath and AgentSHA256 pin the trusted agent binary baked into the image.
	AgentPath   string `json:"agent_path"`
	AgentSHA256 string `json:"agent_sha256"`
	// AgentURL, when set, is a plain https URL the worker downloads the agent from at boot.
	// AgentSHA256 then pins the downloaded release, so a new release needs no new image.
	AgentURL    string `json:"agent_url,omitempty"`
	AppPort     int    `json:"app_port"`
	IngressPort int    `json:"ingress_port"`
	ICEUDPPort  int    `json:"ice_udp_port,omitempty"`
	// ServingCheck, when set, is passed to the worker as --serving-check (ADR-117); empty keeps
	// the worker's own default, so profiles without it render the same boot script as before.
	ServingCheck appdir.ServingCheck `json:"serving_check,omitempty"`
}

var (
	nebiusID   = regexp.MustCompile(`^[a-z][a-z0-9-]{2,63}$`)
	regionName = regexp.MustCompile(`^[a-z]{2,}-[a-z]+[0-9]+$`)
	shapeName  = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,63}$`)
	digestHex  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	agentPath  = regexp.MustCompile(`^/[A-Za-z0-9._/-]{1,255}$`)
	// safeID matches allocation and cluster IDs, which become Nebius names and label values.
	safeID = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
)

// Validate checks offline launch inputs before any credentials are loaded.
func (p Profile) Validate() error {
	if p.Supply.Tenant != "" || len(p.Supply.Quotas) > 0 {
		if err := p.Supply.Validate(); err != nil {
			return err
		}
	}
	if p.WorkerPath != "" && p.WorkerPath != "dial" && p.WorkerPath != "link" {
		return errors.New("nebius profile: worker_path must be dial or link")
	}
	if p.Private && (p.WorkerPath != "link" || p.ICEUDPPort != 0) {
		return errors.New("nebius private workers require link mode without direct ICE ingress")
	}
	for _, id := range []string{p.Project, p.Subnet, p.SecurityGroup, p.ImageID} {
		if !nebiusID.MatchString(id) {
			return errors.New("nebius profile: project, subnet, security group and image must be Nebius IDs")
		}
	}
	if p.ServiceAccountID != "" && !nebiusID.MatchString(p.ServiceAccountID) {
		return errors.New("nebius profile: invalid service account ID")
	}
	if !regionName.MatchString(p.Region) || !shapeName.MatchString(p.Platform) || !shapeName.MatchString(p.Preset) {
		return errors.New("nebius profile: invalid region, platform or preset")
	}
	if err := p.validateBootDisk(); err != nil {
		return err
	}
	if err := p.GPU.Validate(); err != nil {
		return err
	}
	if err := p.presetMatchesGPU(); err != nil {
		return err
	}
	if p.GPU.Count > 0 {
		if !agentPath.MatchString(p.GPUProfilePath) || !digestHex.MatchString(p.GPUProfileSHA256) {
			return errors.New("nebius GPU profile requires a pinned runtime profile path and SHA-256")
		}
	} else if p.GPUProfilePath != "" || p.GPUProfileSHA256 != "" {
		return errors.New("nebius CPU profile cannot carry a GPU runtime profile")
	}
	if p.Billing != nil {
		if err := p.Billing.Validate(); err != nil {
			return err
		}
	}
	if !plainHTTPS(p.ControlURL) {
		return errors.New("nebius profile: control_url must be a plain https URL")
	}
	if !agentPath.MatchString(p.AgentPath) || !digestHex.MatchString(p.AgentSHA256) {
		return errors.New("nebius profile: agent_path and a lowercase agent_sha256 are required")
	}
	if p.AgentURL != "" && !plainHTTPS(p.AgentURL) {
		return errors.New("nebius profile: agent_url must be a plain https URL")
	}
	switch p.ServingCheck {
	case "", appdir.ServingCheckDirectory, appdir.ServingCheckLocal:
	default:
		return errors.New(`nebius profile: serving_check must be "directory" or "local"`)
	}
	ports := []int{p.AppPort, p.IngressPort}
	if p.ICEUDPPort != 0 {
		ports = append(ports, p.ICEUDPPort)
	}
	for i, port := range ports {
		if port < 1024 || port > 65535 {
			return errors.New("nebius profile: ports must be 1024-65535")
		}
		for _, other := range ports[:i] {
			if other == port {
				return errors.New("nebius profile: app, ingress and ICE ports must differ")
			}
		}
	}
	return nil
}

// presetGPUs reads the GPU count a Nebius preset names: 8gpu-128vcpu-1600gb has 8, a CPU preset
// such as 2vcpu-8gb has none.
var presetGPUs = regexp.MustCompile(`^([1-9][0-9]?)gpu-`)

// presetMatchesGPU keeps a profile's declared GPU set equal to its machine (Plan 38 M5): a
// preset with more GPUs than declared would leave GPUs unused and unbilled to any replica, and
// one with fewer could never serve the set. A reviewed GPU quota is spent in GPUs.
func (p Profile) presetMatchesGPU() error {
	named := 0
	if m := presetGPUs.FindStringSubmatch(p.Preset); m != nil {
		named, _ = strconv.Atoi(m[1])
	}
	if named != p.GPU.Count {
		return fmt.Errorf("nebius profile: preset %s has %d GPUs, the profile declares %d", p.Preset, named, p.GPU.Count)
	}
	for _, q := range p.Supply.Quotas {
		if strings.HasPrefix(q.Name, "compute.instance.gpu.") && q.Units != uint64(p.GPU.Count) {
			return fmt.Errorf("nebius profile: GPU quota %s must spend %d units per worker", q.Name, p.GPU.Count)
		}
	}
	return nil
}

// plainHTTPS reports whether raw is an https URL without credentials, query, fragment or
// characters that could break out of the single-quoted boot script.
func plainHTTPS(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil && u.RawQuery == "" &&
		u.Fragment == "" && !strings.ContainsAny(raw, "'\"\\ \n")
}

// profileID identifies the observable launch shape; the allocation ledger records it with the
// intent and adoption requires a match.
func profileID(platform, preset, subnet, securityGroups string) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{platform, preset, subnet, securityGroups}, "\x00")))
	return "nebius:" + hex.EncodeToString(sum[:12])
}

func (p Profile) id() string { return p.networkProfile(p.SecurityGroup, p.Private) }
func (p Profile) networkProfile(groups string, private bool) string {
	if p.WorkerPath == "link" {
		groups += "|link"
	}
	if private {
		groups += "|private"
	}
	return profileID(p.Platform, p.Preset, p.Subnet, groups)
}
func (p Profile) placement() string { return p.Project + "/" + p.Region + "/" + p.Subnet }

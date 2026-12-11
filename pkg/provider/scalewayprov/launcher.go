// Package scalewayprov provisions dedicated GPU VMs on private Scaleway networks. The
// existing outbound worker link carries ingress; no public address or SSH is requested.
package scalewayprov

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/provider/workerboot"
	"github.com/semaphoreinf/platform/pkg/provisioning"
)

var uuid = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
var shape = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
var zone = regexp.MustCompile(`^(fr-par|nl-ams|pl-waw|it-mil)-[1-3]$`)

const maxPages = 100

type Profile struct {
	Organization   string      `json:"organization"`
	Project        string      `json:"project"`
	Zone           string      `json:"zone"`
	Image          string      `json:"image"`
	Type           string      `json:"type"`
	PrivateNetwork string      `json:"private_network"`
	SecurityGroup  string      `json:"security_group"`
	DiskGiB        int64       `json:"disk_gib"`
	GPU            appspec.GPU `json:"gpu"`
	// QuotaName is the reviewed organization quota for this exact zonal GPU product.
	// The observer refuses a global/regional quota instead of counting only one zone.
	QuotaName string `json:"quota_name"`
	workerboot.Config
}

func (p Profile) Validate() error {
	for _, id := range []string{p.Organization, p.Project, p.Image, p.PrivateNetwork, p.SecurityGroup} {
		if !uuid.MatchString(id) {
			return errors.New("Scaleway requires exact organization, project, image, network and security group UUIDs")
		}
	}
	if !zone.MatchString(p.Zone) || !shape.MatchString(p.Type) || p.DiskGiB < 64 || p.DiskGiB > 1024 || p.GPU.Count != 1 || p.GPU.Validate() != nil || !shape.MatchString(p.QuotaName) {
		return errors.New("invalid Scaleway GPU placement or quota binding")
	}
	return p.Config.Validate()
}
func (p Profile) ID() string {
	raw, _ := json.Marshal(p)
	sum := sha256.Sum256(raw)
	return "scaleway:" + hex.EncodeToString(sum[:])
}
func (p Profile) Placement() string {
	return p.Organization + "/" + p.Project + "/" + p.Zone + "/" + p.PrivateNetwork
}

type Launcher struct {
	profile Profile
	token   func(context.Context) (string, error)
	key     []byte
	http    *http.Client
}

func New(profile Profile, token func(context.Context) (string, error), key []byte, transport http.RoundTripper) (*Launcher, error) {
	if err := profile.Validate(); err != nil {
		return nil, err
	}
	if token == nil || len(key) != 32 {
		return nil, errors.New("Scaleway requires process credentials and a 32-byte launch key")
	}
	return &Launcher{profile: profile, token: token, key: append([]byte(nil), key...), http: &http.Client{Transport: transport, Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}
func (l *Launcher) ProviderName() string            { return "scaleway" }
func (l *Launcher) ProfileGPU() appspec.GPU         { return l.profile.GPU }
func (l *Launcher) LaunchProfile() (string, string) { return l.profile.ID(), l.profile.Placement() }
func (l *Launcher) PreparedWorkerCapabilities() appdir.PreparedWorkerCapabilities {
	return appdir.PreparedWorkerCapabilities{VMIsolation: true, PrivateNetwork: true, InstanceIdentity: true, CustomImages: true}
}
func (l *Launcher) CheckPreparedPlacement(s appspec.Spec) error {
	if !s.AllowsGPU(l.profile.GPU) {
		return fmt.Errorf("%w: Scaleway GPU shape mismatch", appdir.ErrPlacementUnavailable)
	}
	return nil
}
func (l *Launcher) Create(context.Context, appdir.CreateRequest) (appdir.CreateResult, error) {
	return appdir.CreateResult{}, appdir.ProviderInvalidProfile
}
func (l *Launcher) base() string                  { return "/instance/v1/zones/" + l.profile.Zone }
func (l *Launcher) tag(kind, value string) string { return "sema-" + kind + "=" + value }
func (l *Launcher) diskName(allocation string) string {
	mac := hmac.New(sha256.New, l.key)
	mac.Write([]byte("scaleway-root-v1|" + allocation))
	return "sema-" + allocation + "-" + hex.EncodeToString(mac.Sum(nil))[:16]
}

type apiError struct {
	status int
	kind   string
}

func (e apiError) Error() string { return "Scaleway API request refused" }
func (l *Launcher) call(ctx context.Context, method, path string, query url.Values, body any, out any) (http.Header, error) {
	if strings.ContainsAny(path, "?#") || !strings.HasPrefix(path, "/") {
		return nil, errors.New("invalid Scaleway API path")
	}
	var raw []byte
	var err error
	content := "application/json"
	if text, ok := body.(string); ok {
		raw = []byte(text)
		content = "text/plain"
	} else if body != nil {
		raw, err = json.Marshal(body)
		if err != nil {
			return nil, err
		}
	}
	if len(raw) > 64<<10 {
		return nil, errors.New("Scaleway request bound exceeded")
	}
	request, err := http.NewRequestWithContext(ctx, method, "https://api.scaleway.com"+path+"?"+query.Encode(), bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	token, err := l.token(ctx)
	if err != nil || token == "" || strings.ContainsAny(token, "\r\n") {
		return nil, errors.New("Scaleway credentials unavailable")
	}
	request.Header.Set("X-Auth-Token", token)
	request.Header.Set("Content-Type", content)
	response, err := l.http.Do(request)
	if err != nil {
		return nil, errors.New("Scaleway request outcome unknown")
	}
	defer response.Body.Close()
	raw, err = io.ReadAll(io.LimitReader(response.Body, (2<<20)+1))
	if err != nil || len(raw) > 2<<20 {
		return nil, errors.New("Scaleway response bound exceeded")
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		var failure struct{ Type string }
		_ = json.Unmarshal(raw, &failure)
		return response.Header, apiError{status: response.StatusCode, kind: failure.Type}
	}
	if out != nil && json.Unmarshal(raw, out) != nil {
		return nil, errors.New("invalid Scaleway response")
	}
	return response.Header, nil
}

type image struct {
	ID, Project, Organization, State, Arch string
	Public                                 bool
}
type privateNIC struct {
	ID      string   `json:"id"`
	Network string   `json:"private_network_id"`
	Server  string   `json:"server_id"`
	IPs     []string `json:"ipam_ip_ids"`
}
type server struct {
	Volumes map[string]struct {
		Name string
		Kind string `json:"volume_type"`
	} `json:"volumes"`
	ID, Name, Project, Organization, Zone, State string
	Type                                         string `json:"commercial_type"`
	Tags                                         []string
	Image                                        image
	SecurityGroup                                struct{ ID string } `json:"security_group"`
	PublicIPs                                    []json.RawMessage   `json:"public_ips"`
	PublicIP                                     json.RawMessage     `json:"public_ip"`
	NICs                                         []privateNIC        `json:"private_nics"`
}

func (l *Launcher) get(ctx context.Context, ref string) (server, bool, error) {
	if !uuid.MatchString(ref) {
		return server{}, false, errors.New("invalid Scaleway server ID")
	}
	var out struct{ Server server }
	_, err := l.call(ctx, "GET", l.base()+"/servers/"+ref, nil, nil, &out)
	var api apiError
	if errors.As(err, &api) && api.status == 404 {
		return server{}, false, nil
	}
	if err != nil {
		return server{}, false, err
	}
	if out.Server.ID != ref {
		return server{}, false, errors.New("wrong Scaleway server response")
	}
	return out.Server, true, nil
}
func (l *Launcher) owned(s server) (string, bool) {
	allocation := ""
	for _, t := range s.Tags {
		if strings.HasPrefix(t, "sema-allocation=") {
			if allocation != "" {
				return "", false
			}
			allocation = strings.TrimPrefix(t, "sema-allocation=")
		}
	}
	return allocation, workerboot.ID.MatchString(allocation) && s.Project == l.profile.Project && s.Organization == l.profile.Organization && s.Zone == l.profile.Zone && slices.Contains(s.Tags, l.tag("profile", l.profile.ID()))
}
func (l *Launcher) resource(s server) (appdir.ProviderResource, error) {
	allocation, ok := l.owned(s)
	if !ok {
		return appdir.ProviderResource{}, errors.New("Scaleway server is not owned by this profile")
	}
	profile := ""
	placement := ""
	if s.Image.ID == l.profile.Image && s.Type == l.profile.Type && s.SecurityGroup.ID == l.profile.SecurityGroup && len(s.PublicIPs) == 0 && (len(s.PublicIP) == 0 || string(s.PublicIP) == "null") && len(s.NICs) == 1 && s.NICs[0].Network == l.profile.PrivateNetwork && s.NICs[0].Server == s.ID {
		profile = l.profile.ID()
		placement = l.profile.Placement()
	}
	phase := appdir.PhasePending
	switch s.State {
	case "running":
		phase = appdir.PhaseRunning
	case "stopped", "stopped in place":
		phase = appdir.PhaseStopped
	case "stopping":
		phase = appdir.PhaseStopping
	}
	return appdir.ProviderResource{AllocationID: allocation, Ref: s.ID, Running: phase == appdir.PhaseRunning, Phase: phase, Profile: profile, Placement: placement}, nil
}
func (l *Launcher) servers(ctx context.Context, query url.Values) ([]server, error) {
	if query == nil {
		query = url.Values{}
	}
	query.Set("per_page", "100")
	out := []server{}
	seen := map[string]bool{}
	expectedTotal := -1
	for page := 1; page <= maxPages; page++ {
		query.Set("page", strconv.Itoa(page))
		var result struct{ Servers []server }
		header, err := l.call(ctx, "GET", l.base()+"/servers", query, nil, &result)
		if err != nil {
			return nil, err
		}
		total, err := strconv.Atoi(header.Get("X-Total-Count"))
		if expectedTotal < 0 {
			expectedTotal = total
		} else if total != expectedTotal {
			return nil, errors.New("Scaleway inventory count changed during pagination")
		}
		if err != nil || total < 0 || total > 10000 || len(result.Servers) > 100 {
			return nil, errors.New("invalid Scaleway pagination")
		}
		for _, s := range result.Servers {
			if !uuid.MatchString(s.ID) || seen[s.ID] {
				return nil, errors.New("repeated Scaleway server")
			}
			seen[s.ID] = true
			out = append(out, s)
		}
		if len(out) == total {
			return out, nil
		}
		if len(out) > total {
			return nil, errors.New("incomplete Scaleway pagination")
		}
	}
	return nil, errors.New("Scaleway inventory page bound")
}
func (l *Launcher) List(ctx context.Context, cluster string) ([]appdir.ProviderResource, error) {
	if !workerboot.ID.MatchString(cluster) {
		return nil, errors.New("invalid cluster")
	}
	items, err := l.servers(ctx, url.Values{"project": {l.profile.Project}, "tags": {l.tag("cluster", cluster)}})
	if err != nil {
		return nil, err
	}
	out := []appdir.ProviderResource{}
	for _, s := range items {
		if !slices.Contains(s.Tags, l.tag("cluster", cluster)) {
			continue
		}
		if _, owned := l.owned(s); !owned {
			continue
		}
		r, err := l.resource(s)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}
func (l *Launcher) InspectAllocation(ctx context.Context, cluster, allocation string) ([]appdir.ProviderResource, error) {
	items, err := l.List(ctx, cluster)
	if err != nil {
		return nil, err
	}
	out := []appdir.ProviderResource{}
	for _, r := range items {
		if r.AllocationID == allocation {
			out = append(out, r)
		}
	}
	return out, nil
}
func (l *Launcher) InspectRef(ctx context.Context, ref string) (appdir.ProviderResource, bool, error) {
	s, found, err := l.get(ctx, ref)
	if err != nil || !found {
		return appdir.ProviderResource{}, found, err
	}
	r, err := l.resource(s)
	return r, err == nil, err
}

func (l *Launcher) CreatePreparedRevision(ctx context.Context, req appdir.CreateRequest) (appdir.CreateResult, error) {
	if !workerboot.ID.MatchString(req.AllocationID) || !workerboot.ID.MatchString(req.Cluster) || req.Organization == "" || req.Revision == "" || req.ResolvedImage == nil {
		return appdir.CreateResult{}, appdir.ProviderInvalidProfile
	}
	spec, err := appspec.Parse(req.Spec)
	if err != nil {
		return appdir.CreateResult{}, appdir.ProviderInvalidProfile
	}
	if (spec.Artifacts == nil) != (req.ArtifactSHA256 == "") || req.CacheVolume != nil {
		return appdir.CreateResult{}, appdir.ProviderInvalidProfile
	}
	if err := appdir.CheckPreparedPlacement(l, spec); err != nil {
		return appdir.CreateResult{}, appdir.ProviderInvalidProfile
	}
	if err := req.ResolvedImage.ValidateFor(spec.Image); err != nil {
		return appdir.CreateResult{}, appdir.ProviderInvalidProfile
	}
	existing, err := l.InspectAllocation(ctx, req.Cluster, req.AllocationID)
	if err != nil {
		return appdir.CreateResult{}, err
	}
	if len(existing) > 1 {
		return appdir.CreateResult{}, errors.New("duplicate Scaleway allocation")
	}
	if len(existing) == 1 {
		return appdir.CreateResult{Ref: existing[0].Ref}, nil
	}
	var result struct{ Server server }
	_, err = l.call(ctx, "POST", l.base()+"/servers", nil, map[string]any{"name": req.AllocationID, "project": l.profile.Project, "commercial_type": l.profile.Type, "image": l.profile.Image, "dynamic_ip_required": false, "enable_ipv6": false, "security_group": l.profile.SecurityGroup, "tags": []string{l.tag("allocation", req.AllocationID), l.tag("cluster", req.Cluster), l.tag("profile", l.profile.ID())}, "volumes": map[string]any{"0": map[string]any{"name": l.diskName(req.AllocationID), "size": l.profile.DiskGiB << 30, "volume_type": "l_ssd"}}}, &result)
	if err != nil {
		var api apiError
		if errors.As(err, &api) {
			if api.status >= 400 && api.status < 500 {
				switch api.kind {
				case "out_of_stock":
					return appdir.CreateResult{}, appdir.ProviderCapacityUnavailable
				case "quotas_exceeded":
					return appdir.CreateResult{}, appdir.ProviderQuotaExceeded
				}
			}
			switch api.status {
			case 400:
				return appdir.CreateResult{}, appdir.ProviderInvalidProfile
			case 401, 403:
				return appdir.CreateResult{}, appdir.ProviderCreatePermissionDenied
			case 429:
				return appdir.CreateResult{}, appdir.ProviderCreateRejected
			}
		}
		return appdir.CreateResult{}, err
	}
	ref := result.Server.ID
	if !uuid.MatchString(ref) {
		return appdir.CreateResult{}, errors.New("Scaleway create receipt missing reference")
	}
	script, err := l.profile.Config.Script("scaleway", l.profile.ID(), req.AllocationID, ref, l.key)
	if err != nil {
		return appdir.CreateResult{}, err
	}
	// Every error after the server create is ambiguous: its reservation and root disk stay
	// owned and are reconciled, even when attaching the network or starting it was refused.
	if _, err = l.call(ctx, "PATCH", l.base()+"/servers/"+ref+"/user_data/cloud-init", nil, script, nil); err != nil {
		return appdir.CreateResult{}, errors.New("Scaleway bootstrap incomplete")
	}
	if _, err = l.call(ctx, "POST", l.base()+"/servers/"+ref+"/private_nics", nil, map[string]string{"private_network_id": l.profile.PrivateNetwork}, nil); err != nil {
		return appdir.CreateResult{}, errors.New("Scaleway private network attach incomplete")
	}
	if _, err = l.call(ctx, "POST", l.base()+"/servers/"+ref+"/action", nil, map[string]string{"action": "poweron"}, nil); err != nil {
		return appdir.CreateResult{}, errors.New("Scaleway poweron outcome unknown")
	}
	return appdir.CreateResult{Ref: ref}, nil
}
func (l *Launcher) Terminate(ctx context.Context, ref string) error {
	s, found, err := l.get(ctx, ref)
	if err != nil || !found {
		return err
	}
	if _, owned := l.owned(s); !owned {
		return errors.New("refusing to terminate foreign Scaleway VM")
	}
	if len(s.PublicIPs) > 0 || (len(s.PublicIP) > 0 && string(s.PublicIP) != "null") {
		return errors.New("refusing to delete unexpected Scaleway public addresses")
	}
	allocation, _ := l.owned(s)
	if len(s.Volumes) > 1 {
		return errors.New("refusing to terminate Scaleway VM with unexpected volumes")
	}
	for _, v := range s.Volumes {
		if v.Name != l.diskName(allocation) || v.Kind != "l_ssd" {
			return errors.New("refusing to terminate Scaleway VM with unowned volume")
		}
	}
	_, err = l.call(ctx, "POST", l.base()+"/servers/"+ref+"/action", nil, map[string]string{"action": "terminate"}, nil)
	return err
}

type volume struct {
	ID, Name, Organization, State string
	Server                        *struct{ ID string }
}

func (l *Launcher) ExpectedChildren() []string { return []string{"root-volume"} }
func (l *Launcher) InspectChildren(ctx context.Context, cluster, allocation string) ([]appdir.ChildResource, error) {
	if !workerboot.ID.MatchString(cluster) || !workerboot.ID.MatchString(allocation) {
		return nil, errors.New("invalid Scaleway allocation")
	}
	out := []appdir.ChildResource{}
	seen := map[string]bool{}
	count := 0
	expectedTotal := -1
	for page := 1; page <= maxPages; page++ {
		var result struct{ Volumes []volume }
		h, err := l.call(ctx, "GET", l.base()+"/volumes", url.Values{"project": {l.profile.Project}, "per_page": {"100"}, "page": {strconv.Itoa(page)}}, nil, &result)
		if err != nil {
			return nil, err
		}
		total, err := strconv.Atoi(h.Get("X-Total-Count"))
		if expectedTotal < 0 {
			expectedTotal = total
		} else if total != expectedTotal {
			return nil, errors.New("Scaleway child count changed during pagination")
		}
		if err != nil || total < 0 || total > 10000 || len(result.Volumes) > 100 {
			return nil, errors.New("invalid Scaleway child pagination")
		}
		for _, v := range result.Volumes {
			if !uuid.MatchString(v.ID) || seen[v.ID] {
				return nil, errors.New("repeated Scaleway volume")
			}
			seen[v.ID] = true
			count++
			if v.Name == l.diskName(allocation) && v.Organization == l.profile.Organization {
				out = append(out, appdir.ChildResource{Kind: "root-volume", Ref: v.ID, State: v.State, Deletable: v.Server == nil && v.State == "available"})
			}
		}
		if count == total {
			return out, nil
		}
		if count > total {
			return nil, errors.New("incomplete Scaleway child pagination")
		}
	}
	return nil, errors.New("Scaleway child page bound")
}
func (l *Launcher) DeleteChild(ctx context.Context, child appdir.ChildResource) error {
	if child.Kind != "root-volume" || !uuid.MatchString(child.Ref) || !child.Deletable {
		return errors.New("invalid Scaleway child deletion")
	}
	var result struct{ Volume volume }
	_, err := l.call(ctx, "GET", l.base()+"/volumes/"+child.Ref, nil, nil, &result)
	var api apiError
	if errors.As(err, &api) && api.status == 404 {
		return nil
	}
	if err != nil {
		return err
	}
	v := result.Volume
	// The name includes a key-derived allocation binding; recheck ownership and detachment
	// immediately before delete. Never delete a merely similarly named volume.
	if v.ID != child.Ref || v.Organization != l.profile.Organization || v.Server != nil || v.State != "available" || !l.ownedDiskName(v.Name) {
		return errors.New("refusing to delete foreign or attached Scaleway volume")
	}
	_, err = l.call(ctx, "DELETE", l.base()+"/volumes/"+child.Ref, nil, nil, nil)
	if errors.As(err, &api) && api.status == 404 {
		return nil
	}
	return err
}
func (l *Launcher) ownedDiskName(name string) bool {
	if !strings.HasPrefix(name, "sema-") || len(name) < 22 {
		return false
	}
	allocation := strings.TrimSuffix(strings.TrimPrefix(name, "sema-"), name[len(name)-17:])
	return workerboot.ID.MatchString(allocation) && hmac.Equal([]byte(name), []byte(l.diskName(allocation)))
}

func (l *Launcher) VerifyWorker(ctx context.Context, q appdir.WorkerChallenge, proof string) (appdir.WorkerRoute, error) {
	if !workerboot.ID.MatchString(q.Allocation) || !uuid.MatchString(q.ProviderRef) || q.ProfileID != l.profile.ID() || !time.Now().Before(q.ExpiresAt) {
		return appdir.WorkerRoute{}, errors.New("invalid Scaleway worker challenge")
	}
	want := workerboot.Prove(workerboot.Credential(l.key, "scaleway", l.profile.ID(), q.Allocation), q)
	if !hmac.Equal([]byte(proof), []byte(want)) {
		return appdir.WorkerRoute{}, errors.New("invalid Scaleway worker proof")
	}
	if err := l.securityGroup(ctx); err != nil {
		return appdir.WorkerRoute{}, err
	}
	s, found, err := l.get(ctx, q.ProviderRef)
	if err != nil || !found {
		return appdir.WorkerRoute{}, errors.New("Scaleway worker not observed")
	}
	r, err := l.resource(s)
	if err != nil || r.AllocationID != q.Allocation || r.Profile != l.profile.ID() || r.Placement != l.profile.Placement() || !r.Running || len(s.NICs) != 1 || s.NICs[0].Network != l.profile.PrivateNetwork || s.NICs[0].Server != s.ID {
		return appdir.WorkerRoute{}, errors.New("Scaleway worker differs from launch profile")
	}
	for _, ipID := range s.NICs[0].IPs {
		if !uuid.MatchString(ipID) {
			return appdir.WorkerRoute{}, errors.New("invalid Scaleway IPAM reference")
		}
		var ip struct {
			ID, Address string
			Project     string `json:"project_id"`
			Resource    struct{ ID, Type string }
			Source      struct {
				Network string `json:"private_network_id"`
			}
		}
		region := l.profile.Zone[:len(l.profile.Zone)-2]
		_, err = l.call(ctx, "GET", "/ipam/v1/regions/"+region+"/ips/"+ipID, nil, nil, &ip)
		if err != nil {
			return appdir.WorkerRoute{}, err
		}
		prefix, err := netip.ParsePrefix(ip.Address)
		if err == nil && prefix.Addr().Is4() && prefix.Addr().IsPrivate() && ip.ID == ipID && ip.Project == l.profile.Project && ip.Resource.Type == "instance_private_nic" && ip.Resource.ID == s.NICs[0].ID && ip.Source.Network == l.profile.PrivateNetwork {
			return appdir.WorkerRoute{Host: prefix.Addr().String(), IngressPort: l.profile.IngressPort}, nil
		}
	}
	return appdir.WorkerRoute{}, errors.New("no independently verified Scaleway private address")
}

// ObserveSupply accepts only an exact zonal product quota and counts the entire organization
// in that zone, including stopped VMs. Unknown broader quota policies refuse new starts.
func (l *Launcher) ObserveSupply(ctx context.Context) (provisioning.Facts, error) {
	f := provisioning.Facts{Account: provisioning.Unknown, Image: provisioning.Unknown, Quota: provisioning.Unknown, Offered: provisioning.Unknown}
	var project struct {
		ID           string
		Organization string `json:"organization_id"`
	}
	_, err := l.call(ctx, "GET", "/account/v3/projects/"+l.profile.Project, nil, nil, &project)
	if err != nil {
		return f, err
	}
	if project.ID != l.profile.Project || project.Organization != l.profile.Organization {
		f.Account = provisioning.Denied
		return f, nil
	}
	f.Account = provisioning.Ready
	if err := l.securityGroup(ctx); err != nil {
		return f, err
	}
	var im struct{ Image image }
	_, err = l.call(ctx, "GET", l.base()+"/images/"+l.profile.Image, nil, nil, &im)
	if err != nil {
		return f, err
	}
	f.Image = provisioning.Denied
	if im.Image.ID == l.profile.Image && !im.Image.Public && im.Image.Organization == l.profile.Organization && im.Image.State == "available" && im.Image.Arch == "x86_64" {
		f.Image = provisioning.Ready
	}
	var availability struct {
		Servers map[string]struct{ Availability string }
	}
	_, err = l.call(ctx, "GET", l.base()+"/products/servers/availability", nil, nil, &availability)
	if err != nil {
		return f, err
	}
	f.Offered = provisioning.Denied
	if _, ok := availability.Servers[l.profile.Type]; ok {
		f.Offered = provisioning.Ready
	}
	var quota struct {
		Name         string
		LocalityType string `json:"locality_type"`
		Limits       []struct {
			Zone      string
			Limit     *uint64
			Unlimited *bool
		}
	}
	_, err = l.call(ctx, "GET", "/iam/v1alpha1/quota/"+l.profile.QuotaName, url.Values{"organization_id": {l.profile.Organization}}, nil, &quota)
	if err != nil {
		return f, err
	}
	if quota.Name != l.profile.QuotaName {
		return f, errors.New("wrong Scaleway quota")
	}
	var limit *uint64
	for _, q := range quota.Limits {
		if q.Zone == l.profile.Zone && q.Limit != nil && q.Unlimited == nil {
			if limit != nil {
				return f, errors.New("duplicate Scaleway quota locality")
			}
			limit = q.Limit
		}
	}
	if limit == nil || *limit > 1000000 {
		return f, errors.New("Scaleway requires a bounded zonal GPU quota")
	}
	servers, err := l.servers(ctx, url.Values{"organization": {l.profile.Organization}})
	if err != nil {
		return f, err
	}
	used := uint64(0)
	for _, s := range servers {
		if s.Organization != l.profile.Organization || s.Zone != l.profile.Zone {
			return f, errors.New("wrong Scaleway quota inventory scope")
		}
		if s.Type == l.profile.Type {
			used++
		}
	}
	f.Quota = provisioning.Ready
	if *limit > used {
		f.AvailableMachines = int64(*limit - used)
	}
	return f, nil
}

func (l *Launcher) securityGroup(ctx context.Context) error {
	var r struct {
		Group struct {
			ID, Project, Organization string
			Inbound                   string `json:"inbound_default_policy"`
			Stateful                  bool
		} `json:"security_group"`
	}
	if _, err := l.call(ctx, "GET", l.base()+"/security_groups/"+l.profile.SecurityGroup, nil, nil, &r); err != nil {
		return err
	}
	if r.Group.ID != l.profile.SecurityGroup || r.Group.Project != l.profile.Project || r.Group.Organization != l.profile.Organization || r.Group.Inbound != "drop" || !r.Group.Stateful {
		return errors.New("Scaleway private worker requires a stateful default-deny security group")
	}
	var rules struct{ Rules []json.RawMessage }
	h, err := l.call(ctx, "GET", l.base()+"/security_groups/"+l.profile.SecurityGroup+"/rules", url.Values{"per_page": {"100"}, "page": {"1"}}, nil, &rules)
	if err != nil {
		return err
	}
	if h.Get("X-Total-Count") != "0" || len(rules.Rules) != 0 {
		return errors.New("Scaleway worker security group must have no ingress exceptions")
	}
	return nil
}

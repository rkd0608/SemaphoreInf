// Package digitaloceanprov runs dedicated GPU Droplets using exact private image IDs,
// VPC-only networking and Semafore's existing outbound worker link.
package digitaloceanprov

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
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

var slug = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,95}$`)
var accountID = regexp.MustCompile(`^[a-zA-Z0-9-]{16,64}$`)
var uuid = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type Profile struct {
	// Account is the team UUID, or account UUID for a personal account.
	Account  string                      `json:"account"`
	Region   string                      `json:"region"`
	Size     string                      `json:"size"`
	Image    int64                       `json:"image"`
	VPC      string                      `json:"vpc"`
	Firewall string                      `json:"firewall"`
	GPU      appspec.GPU                 `json:"gpu"`
	GPUQuota *provisioning.QuotaEvidence `json:"gpu_quota,omitempty"`
	workerboot.Config
}

func (p Profile) Validate() error {
	if !accountID.MatchString(p.Account) || !slug.MatchString(p.Region) || !slug.MatchString(p.Size) || !strings.HasPrefix(p.Size, "gpu-") || p.Image < 1 || !uuid.MatchString(p.VPC) || !uuid.MatchString(p.Firewall) || p.GPU.Count != 1 || p.GPU.Validate() != nil {
		return errors.New("DigitalOcean requires exact account, region, GPU size, private image, VPC and firewall")
	}
	if p.GPUQuota != nil && !p.GPUQuota.Valid(p.Account, p.GPU.Type, p.GPUQuota.ObservedAt) {
		return errors.New("DigitalOcean GPU quota evidence has invalid scope, digest or lifetime")
	}
	return p.Config.Validate()
}
func (p Profile) ID() string {
	// Operational quota evidence can refresh without changing worker identity.
	p.GPUQuota = nil
	raw, _ := json.Marshal(p)
	sum := sha256.Sum256(raw)
	return "digitalocean:" + hex.EncodeToString(sum[:])
}
func (p Profile) Placement() string { return p.Account + "/" + p.Region + "/" + p.VPC }

type Launcher struct {
	profile Profile
	token   func(context.Context) (string, error)
	key     []byte
	http    *http.Client
}

func New(p Profile, token func(context.Context) (string, error), key []byte, transport http.RoundTripper) (*Launcher, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	if token == nil || len(key) != 32 {
		return nil, errors.New("DigitalOcean requires process credentials and a 32-byte launch key")
	}
	if p.GPUQuota != nil {
		copy := *p.GPUQuota
		p.GPUQuota = &copy
	}
	return &Launcher{p, token, append([]byte(nil), key...), &http.Client{Transport: transport, Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

func (l *Launcher) SupplyEvidence() provisioning.Evidence {
	e := provisioning.Evidence{QuotaSource: "operator_receipt"}
	if q := l.profile.GPUQuota; q != nil {
		e.ReceiptSHA256 = q.ReceiptSHA256
		e.ObservedAt = q.ObservedAt
		e.ExpiresAt = q.ExpiresAt
	}
	return e
}
func (l *Launcher) ProviderName() string            { return "digitalocean" }
func (l *Launcher) ProfileGPU() appspec.GPU         { return l.profile.GPU }
func (l *Launcher) LaunchProfile() (string, string) { return l.profile.ID(), l.profile.Placement() }
func (l *Launcher) PreparedWorkerCapabilities() appdir.PreparedWorkerCapabilities {
	return appdir.PreparedWorkerCapabilities{VMIsolation: true, PrivateNetwork: true, InstanceIdentity: true, CustomImages: true}
}
func (l *Launcher) CheckPreparedPlacement(s appspec.Spec) error {
	if !s.AllowsGPU(l.profile.GPU) {
		return appdir.ErrPlacementUnavailable
	}
	return nil
}
func (l *Launcher) Create(context.Context, appdir.CreateRequest) (appdir.CreateResult, error) {
	return appdir.CreateResult{}, appdir.ProviderInvalidProfile
}
func (l *Launcher) tag(kind, value string) string { return "sema:" + kind + ":" + value }

type apiError struct{ status int }

func (e apiError) Error() string { return "DigitalOcean API request refused" }
func (l *Launcher) call(ctx context.Context, method, path string, query url.Values, body, out any) error {
	if !strings.HasPrefix(path, "/v2/") || strings.ContainsAny(path, "?#") {
		return errors.New("invalid DigitalOcean API path")
	}
	var raw []byte
	var err error
	if body != nil {
		raw, err = json.Marshal(body)
		if err != nil {
			return err
		}
	}
	if len(raw) > 64<<10 {
		return errors.New("DigitalOcean request bound exceeded")
	}
	req, err := http.NewRequestWithContext(ctx, method, "https://api.digitalocean.com"+path+"?"+query.Encode(), bytes.NewReader(raw))
	if err != nil {
		return err
	}
	token, err := l.token(ctx)
	if err != nil || token == "" || strings.ContainsAny(token, "\r\n") {
		return errors.New("DigitalOcean credentials unavailable")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := l.http.Do(req)
	if err != nil {
		return errors.New("DigitalOcean request outcome unknown")
	}
	defer resp.Body.Close()
	raw, err = io.ReadAll(io.LimitReader(resp.Body, (2<<20)+1))
	if err != nil || len(raw) > 2<<20 {
		return errors.New("DigitalOcean response bound exceeded")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return apiError{resp.StatusCode}
	}
	if out != nil && json.Unmarshal(raw, out) != nil {
		return errors.New("invalid DigitalOcean response")
	}
	return nil
}

type image struct {
	ID      int64
	Public  bool
	Status  string
	Regions []string
	Type    string
}
type droplet struct {
	ID           int64
	Name, Status string
	Image        image
	Region       struct{ Slug string }
	Size         string `json:"size_slug"`
	VPC          string `json:"vpc_uuid"`
	Tags         []string
	Volumes      []string `json:"volume_ids"`
	Networks     struct {
		V4 []struct {
			IP   string `json:"ip_address"`
			Type string
		}
		V6 []json.RawMessage
	}
}

func (l *Launcher) get(ctx context.Context, ref string) (droplet, bool, error) {
	if _, err := l.account(ctx); err != nil {
		return droplet{}, false, err
	}
	id, err := strconv.ParseInt(ref, 10, 64)
	if err != nil || id < 1 || strconv.FormatInt(id, 10) != ref {
		return droplet{}, false, errors.New("invalid Droplet reference")
	}
	var result struct{ Droplet droplet }
	err = l.call(ctx, "GET", "/v2/droplets/"+ref, nil, nil, &result)
	var api apiError
	if errors.As(err, &api) && api.status == 404 {
		return droplet{}, false, nil
	}
	if err != nil {
		return droplet{}, false, err
	}
	if result.Droplet.ID != id {
		return droplet{}, false, errors.New("wrong Droplet response")
	}
	return result.Droplet, true, nil
}
func (l *Launcher) owned(d droplet) (string, bool) {
	allocation := ""
	for _, tag := range d.Tags {
		if strings.HasPrefix(tag, "sema:allocation:") {
			if allocation != "" {
				return "", false
			}
			allocation = strings.TrimPrefix(tag, "sema:allocation:")
		}
	}
	return allocation, workerboot.ID.MatchString(allocation) && d.Name == allocation && slices.Contains(d.Tags, l.tag("profile", l.profile.ID()))
}
func (l *Launcher) privateAddress(d droplet) (string, error) {
	if len(d.Networks.V6) > 0 || len(d.Networks.V4) != 1 {
		return "", errors.New("Droplet must have only one private IPv4")
	}
	n := d.Networks.V4[0]
	ip, err := netip.ParseAddr(n.IP)
	if err != nil || !ip.Is4() || !ip.IsPrivate() || n.Type != "private" {
		return "", errors.New("Droplet has no private route")
	}
	return ip.String(), nil
}
func (l *Launcher) resource(d droplet) (appdir.ProviderResource, error) {
	allocation, ok := l.owned(d)
	if !ok {
		return appdir.ProviderResource{}, errors.New("Droplet not owned by this profile")
	}
	phase := appdir.PhasePending
	switch d.Status {
	case "active":
		phase = appdir.PhaseRunning
	case "off", "archive":
		phase = appdir.PhaseStopped
	}
	profile, placement := "", ""
	if _, err := l.privateAddress(d); err == nil && d.Image.ID == l.profile.Image && d.Region.Slug == l.profile.Region && d.Size == l.profile.Size && d.VPC == l.profile.VPC && len(d.Volumes) == 0 {
		profile, placement = l.LaunchProfile()
	}
	return appdir.ProviderResource{AllocationID: allocation, Ref: strconv.FormatInt(d.ID, 10), Running: phase == appdir.PhaseRunning, Phase: phase, Profile: profile, Placement: placement}, nil
}

func (l *Launcher) droplets(ctx context.Context, query url.Values) ([]droplet, error) {
	if query == nil {
		query = url.Values{}
	}
	query.Set("per_page", "200")
	out := []droplet{}
	seen := map[int64]bool{}
	for page := 1; page <= 100; page++ {
		query.Set("page", strconv.Itoa(page))
		var r struct {
			Droplets []droplet
			Meta     struct{ Total int }
			Links    struct{ Pages struct{ Next string } }
		}
		if err := l.call(ctx, "GET", "/v2/droplets", query, nil, &r); err != nil {
			return nil, err
		}
		if r.Meta.Total < 0 || r.Meta.Total > 20000 || len(r.Droplets) > 200 {
			return nil, errors.New("DigitalOcean inventory bound exceeded")
		}
		for _, d := range r.Droplets {
			if d.ID < 1 || seen[d.ID] {
				return nil, errors.New("repeated DigitalOcean inventory")
			}
			seen[d.ID] = true
			out = append(out, d)
		}
		if r.Links.Pages.Next == "" {
			if len(out) != r.Meta.Total {
				return nil, errors.New("incomplete DigitalOcean inventory")
			}
			return out, nil
		}
		// Never follow provider-controlled URLs with credentials. Only an exact next page
		// on the fixed endpoint, retaining the original filters, is accepted.
		next, err := url.Parse(r.Links.Pages.Next)
		if err != nil || next.Scheme != "https" || next.Host != "api.digitalocean.com" || next.Path != "/v2/droplets" || next.User != nil || next.Fragment != "" {
			return nil, errors.New("invalid DigitalOcean continuation URL")
		}
		want := url.Values{}
		for k, v := range query {
			want[k] = append([]string(nil), v...)
		}
		want.Set("page", strconv.Itoa(page+1))
		if next.Query().Encode() != want.Encode() {
			return nil, errors.New("repeated or mismatched DigitalOcean continuation")
		}
	}
	return nil, errors.New("DigitalOcean inventory page bound")
}
func (l *Launcher) List(ctx context.Context, cluster string) ([]appdir.ProviderResource, error) {
	if _, err := l.account(ctx); err != nil {
		return nil, err
	}
	if !workerboot.ID.MatchString(cluster) {
		return nil, errors.New("invalid cluster")
	}
	items, err := l.droplets(ctx, url.Values{"tag_name": {l.tag("cluster", cluster)}})
	if err != nil {
		return nil, err
	}
	out := []appdir.ProviderResource{}
	for _, d := range items {
		if !slices.Contains(d.Tags, l.tag("cluster", cluster)) {
			continue
		}
		if _, ok := l.owned(d); !ok {
			continue
		}
		r, err := l.resource(d)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}
func (l *Launcher) InspectAllocation(ctx context.Context, cluster, allocation string) ([]appdir.ProviderResource, error) {
	all, err := l.List(ctx, cluster)
	if err != nil {
		return nil, err
	}
	out := []appdir.ProviderResource{}
	for _, d := range all {
		if d.AllocationID == allocation {
			out = append(out, d)
		}
	}
	return out, nil
}
func (l *Launcher) InspectRef(ctx context.Context, ref string) (appdir.ProviderResource, bool, error) {
	d, found, err := l.get(ctx, ref)
	if err != nil || !found {
		return appdir.ProviderResource{}, found, err
	}
	r, err := l.resource(d)
	return r, err == nil, err
}

func (l *Launcher) CreatePreparedRevision(ctx context.Context, req appdir.CreateRequest) (appdir.CreateResult, error) {
	if !workerboot.ID.MatchString(req.AllocationID) || !workerboot.ID.MatchString(req.Cluster) || req.Organization == "" || req.Revision == "" || req.ResolvedImage == nil {
		return appdir.CreateResult{}, appdir.ProviderInvalidProfile
	}
	spec, err := appspec.Parse(req.Spec)
	if err != nil || appdir.CheckPreparedPlacement(l, spec) != nil || req.ResolvedImage.ValidateFor(spec.Image) != nil {
		return appdir.CreateResult{}, appdir.ProviderInvalidProfile
	}
	if (spec.Artifacts == nil) != (req.ArtifactSHA256 == "") || req.CacheVolume != nil {
		return appdir.CreateResult{}, appdir.ProviderInvalidProfile
	}
	existing, err := l.InspectAllocation(ctx, req.Cluster, req.AllocationID)
	if err != nil {
		return appdir.CreateResult{}, err
	}
	if len(existing) > 1 {
		return appdir.CreateResult{}, errors.New("duplicate Droplet allocation")
	}
	if len(existing) == 1 {
		return appdir.CreateResult{Ref: existing[0].Ref}, nil
	}
	script, err := l.profile.Config.Script("digitalocean", l.profile.ID(), req.AllocationID, "metadata", l.key)
	if err != nil {
		return appdir.CreateResult{}, err
	}
	// Metadata only supplies a candidate resource ID. Enrollment independently reads the
	// provider API and checks image, account, VPC, shape and the allocation-bound proof.
	script = strings.Replace(script, "printf '%s' 'metadata' > /run/semaphore/provider-ref", `ref=$(curl --noproxy '*' -fsS --max-time 5 http://169.254.169.254/metadata/v1/id)
case "$ref" in ''|*[!0-9]*) exit 1;; esac
printf '%s' "$ref" > /run/semaphore/provider-ref`, 1)
	var r struct{ Droplet droplet }
	err = l.call(ctx, "POST", "/v2/droplets", nil, map[string]any{"name": req.AllocationID, "region": l.profile.Region, "size": l.profile.Size, "image": l.profile.Image, "vpc_uuid": l.profile.VPC, "public_networking": false, "ipv6": false, "backups": false, "with_droplet_agent": false, "tags": []string{l.tag("cluster", req.Cluster), l.tag("allocation", req.AllocationID), l.tag("profile", l.profile.ID())}, "user_data": script}, &r)
	if err != nil {
		var api apiError
		if errors.As(err, &api) {
			switch api.status {
			case 400:
				return appdir.CreateResult{}, appdir.ProviderInvalidProfile
			case 422:
				return appdir.CreateResult{}, appdir.ProviderCreateRejected
			case 401, 403:
				return appdir.CreateResult{}, appdir.ProviderCreatePermissionDenied
			case 429:
				return appdir.CreateResult{}, appdir.ProviderCreateRejected
			}
		}
		return appdir.CreateResult{}, err
	}
	if r.Droplet.ID < 1 {
		return appdir.CreateResult{}, errors.New("Droplet create receipt missing reference")
	}
	return appdir.CreateResult{Ref: strconv.FormatInt(r.Droplet.ID, 10)}, nil
}
func (l *Launcher) Terminate(ctx context.Context, ref string) error {
	d, found, err := l.get(ctx, ref)
	if err != nil || !found {
		return err
	}
	if _, ok := l.owned(d); !ok {
		return errors.New("refusing to terminate foreign Droplet")
	}
	err = l.call(ctx, "DELETE", "/v2/droplets/"+ref, nil, nil, nil)
	var api apiError
	if errors.As(err, &api) && api.status == 404 {
		return nil
	}
	return err
}

// No persistent volumes, snapshots, reserved IPs or backups are created. The root and GPU
// scratch disks belong to the Droplet and disappear with it. Attached external volumes are
// rejected by identity inspection and are never deleted by this adapter.
func (l *Launcher) ExpectedChildren() []string { return nil }
func (l *Launcher) InspectChildren(context.Context, string, string) ([]appdir.ChildResource, error) {
	return []appdir.ChildResource{}, nil
}
func (l *Launcher) DeleteChild(context.Context, appdir.ChildResource) error {
	return errors.New("DigitalOcean adapter creates no detachable children")
}

func (l *Launcher) VerifyWorker(ctx context.Context, q appdir.WorkerChallenge, proof string) (appdir.WorkerRoute, error) {
	if q.ProfileID != l.profile.ID() || !workerboot.ID.MatchString(q.Allocation) || !time.Now().Before(q.ExpiresAt) {
		return appdir.WorkerRoute{}, errors.New("invalid Droplet worker challenge")
	}
	want := workerboot.Prove(workerboot.Credential(l.key, "digitalocean", l.profile.ID(), q.Allocation), q)
	if !hmac.Equal([]byte(want), []byte(proof)) {
		return appdir.WorkerRoute{}, errors.New("invalid Droplet worker proof")
	}
	if _, err := l.account(ctx); err != nil {
		return appdir.WorkerRoute{}, err
	}
	d, found, err := l.get(ctx, q.ProviderRef)
	if err != nil || !found {
		return appdir.WorkerRoute{}, errors.New("Droplet worker not observed")
	}
	r, err := l.resource(d)
	if err != nil || r.AllocationID != q.Allocation || r.Profile != q.ProfileID || !r.Running {
		return appdir.WorkerRoute{}, errors.New("Droplet worker differs from launch profile")
	}
	if err := l.firewall(ctx); err != nil {
		return appdir.WorkerRoute{}, err
	}
	host, err := l.privateAddress(d)
	if err != nil {
		return appdir.WorkerRoute{}, err
	}
	return appdir.WorkerRoute{Host: host, IngressPort: l.profile.IngressPort}, nil
}
func (l *Launcher) account(ctx context.Context) (int64, error) {
	var r struct {
		Account struct {
			UUID, Status string
			Team         *struct{ UUID string }
			Limit        int64 `json:"droplet_limit"`
		}
	}
	if err := l.call(ctx, "GET", "/v2/account", nil, nil, &r); err != nil {
		return 0, err
	}
	id := r.Account.UUID
	if r.Account.Team != nil {
		id = r.Account.Team.UUID
	}
	if id != l.profile.Account || r.Account.Status != "active" || r.Account.Limit < 0 || r.Account.Limit > 1000000 {
		return 0, errors.New("DigitalOcean account unavailable or mismatched")
	}
	return r.Account.Limit, nil
}
func (l *Launcher) firewall(ctx context.Context) error {
	var r struct {
		Firewall struct {
			ID, Status string
			Tags       []string
			Inbound    []json.RawMessage `json:"inbound_rules"`
		}
	}
	if err := l.call(ctx, "GET", "/v2/firewalls/"+l.profile.Firewall, nil, nil, &r); err != nil {
		return err
	}
	if r.Firewall.ID != l.profile.Firewall || r.Firewall.Status != "succeeded" || len(r.Firewall.Inbound) != 0 || !slices.Contains(r.Firewall.Tags, l.tag("profile", l.profile.ID())) {
		return errors.New("DigitalOcean firewall must deny all inbound and bind this profile")
	}
	return nil
}
func (l *Launcher) ObserveSupply(ctx context.Context) (provisioning.Facts, error) {
	f := provisioning.Facts{Account: provisioning.Unknown, Image: provisioning.Unknown, Quota: provisioning.Unknown, Offered: provisioning.Unknown}
	limit, err := l.account(ctx)
	if err != nil {
		return f, err
	}
	f.Account = provisioning.Ready
	if err := l.firewall(ctx); err != nil {
		return f, err
	}
	var im struct{ Image image }
	if err := l.call(ctx, "GET", "/v2/images/"+strconv.FormatInt(l.profile.Image, 10), nil, nil, &im); err != nil {
		return f, err
	}
	f.Image = provisioning.Denied
	if im.Image.ID == l.profile.Image && !im.Image.Public && im.Image.Status == "available" && slices.Contains(im.Image.Regions, l.profile.Region) {
		f.Image = provisioning.Ready
	}
	var sizes struct {
		Sizes []struct {
			Slug      string
			Available bool
			Regions   []string
		}
		Links struct{ Pages struct{ Next string } }
	}
	if err := l.call(ctx, "GET", "/v2/sizes", url.Values{"per_page": {"200"}}, nil, &sizes); err != nil {
		return f, err
	}
	if sizes.Links.Pages.Next != "" {
		return f, errors.New("DigitalOcean sizes require complete inventory")
	}
	f.Offered = provisioning.Denied
	for _, s := range sizes.Sizes {
		if s.Slug == l.profile.Size && s.Available && slices.Contains(s.Regions, l.profile.Region) {
			f.Offered = provisioning.Ready
		}
	}
	// Public /account reports only the general Droplet limit. GPU quota is independent;
	// never turn the generic number into a fabricated GPU entitlement.
	if !l.profile.GPUQuota.Valid(l.profile.Account, l.profile.GPU.Type, time.Now()) {
		return f, nil
	}
	all, err := l.droplets(ctx, nil)
	if err != nil {
		return f, err
	}
	gpuUsed := int64(0)
	for _, d := range all {
		if strings.HasPrefix(d.Size, "gpu-") {
			gpuUsed++
		}
	}
	remaining := min(limit-int64(len(all)), l.profile.GPUQuota.Limit-gpuUsed)
	f.Quota = provisioning.Ready
	if remaining > 0 {
		f.AvailableMachines = remaining
	}
	return f, nil
}

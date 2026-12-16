package appapi

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"net/netip"
)

// HostClient is management-only. Its credential is never passed to allocation
// agents or mounted into customer containers. Redirects cannot forward it.
type HostClient struct {
	base, host string
	http       *http.Client
	mu         sync.RWMutex
	credential appdir.HostCredential
}
type HostClientOptions struct {
	HTTP          *http.Client
	AllowLoopback bool
}
type HostBootstrap struct {
	Host, Ref, Profile, Placement string
	Epoch                         int64
	Inventory                     appdir.HostInventory
}
type HostProver func(context.Context, appdir.HostChallenge) (string, error)
type HostDelegation struct {
	Plan       appdir.HostWorkPlan     `json:"plan"`
	Credential appdir.WorkerCredential `json:"credential"`
}

func NewHostClient(base, host string, opts HostClientOptions) (*HostClient, error) {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") || strings.ContainsAny(host, "/?#\\\x00\r\n") || host == "" {
		return nil, errors.New("invalid host control origin or ID")
	}
	if u.Scheme != "https" && !(opts.AllowLoopback && u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost" || u.Hostname() == "::1")) {
		return nil, errors.New("host control requires HTTPS")
	}
	client := http.Client{Timeout: 20 * time.Second}
	if opts.HTTP != nil {
		client = *opts.HTTP
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if client.Timeout == 0 || client.Timeout > 20*time.Second {
		client.Timeout = 20 * time.Second
	}
	return &HostClient{base: strings.TrimRight(base, "/"), host: host, http: &client}, nil
}

type HostAPIError struct{ Status int }

func (e *HostAPIError) Error() string { return "host control request refused" }
func (c *HostClient) call(ctx context.Context, method, path, token string, body, out any) error {
	raw, err := json.Marshal(body)
	if err != nil || len(raw) > 256<<10 {
		return errors.New("invalid host request size")
	}
	if method == "GET" {
		raw = nil
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+"/v1/host-enrollment/"+url.PathEscape(c.host)+path, bytes.NewReader(raw))
	if err != nil {
		return errors.New("invalid host request")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return errors.New("host control outcome unknown")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &HostAPIError{Status: resp.StatusCode}
	}
	if resp.ContentLength > 4<<20 {
		return errors.New("host response exceeds bound")
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, (4<<20)+1))
	if err != nil || len(data) > 4<<20 {
		return errors.New("host response exceeds bound")
	}
	var envelope struct {
		OK   bool            `json:"ok"`
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal(data, &envelope) != nil || !envelope.OK {
		return errors.New("invalid host control response")
	}
	if out != nil && json.Unmarshal(envelope.Data, out) != nil {
		return errors.New("invalid host control data")
	}
	return nil
}

func (c *HostClient) Install(credential appdir.HostCredential) error {
	if credential.Member.ID != c.host || credential.Member.Kind != appdir.KindHost || credential.Member.Epoch < 1 || credential.HostEpoch < 1 || len(credential.Token) != 67 || !strings.HasPrefix(credential.Token, appdir.HostTokenPrefix) {
		return errors.New("invalid host credential")
	}
	if ip, err := netip.ParseAddr(credential.PrivateHost); err != nil || !ip.IsPrivate() || ip.Is4In6() {
		return errors.New("host credential requires verified private route")
	}
	c.mu.Lock()
	c.credential = credential
	c.mu.Unlock()
	return nil
}
func (c *HostClient) Credential() appdir.HostCredential {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.credential
}

func (c *HostClient) Enroll(ctx context.Context, b HostBootstrap, prove HostProver, ttl time.Duration) error {
	if b.Host != c.host || b.Epoch < 1 || prove == nil || ttl < time.Second || ttl > 5*time.Minute {
		return errors.New("invalid host bootstrap")
	}
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		return err
	}
	defer clear(private)
	key := base64.RawURLEncoding.EncodeToString(public)
	target := appdir.HostChallenge{Host: b.Host, HostEpoch: b.Epoch, Ref: b.Ref, Profile: b.Profile, Placement: b.Placement, PublicKey: key, InventorySHA256: b.Inventory.Digest()}
	proof, err := prove(ctx, target)
	if err != nil {
		return errors.New("host identity proof unavailable")
	}
	var q appdir.HostChallenge
	if err := c.call(ctx, "POST", "/claim", "", map[string]any{"public_key": key, "provider_ref": b.Ref, "provider_proof": proof, "inventory": b.Inventory}, &q); err != nil {
		return err
	}
	if q.Host != target.Host || q.HostEpoch != target.HostEpoch || q.Ref != target.Ref || q.Profile != target.Profile || q.Placement != target.Placement || q.PublicKey != key || q.InventorySHA256 != target.InventorySHA256 || q.Nonce == "" || q.AgentEpoch < 1 {
		return errors.New("host challenge differs from bootstrap")
	}
	proof, err = prove(ctx, q)
	if err != nil {
		return errors.New("host challenge proof unavailable")
	}
	sig := base64.RawURLEncoding.EncodeToString(ed25519.Sign(private, q.Binding()))
	body := map[string]any{"nonce": q.Nonce, "signature": sig, "provider_proof": proof, "ttl_ms": ttl.Milliseconds(), "inventory": b.Inventory}
	for attempt := 0; attempt < 3; attempt++ {
		var credential appdir.HostCredential
		err = c.call(ctx, "POST", "/redeem", "", body, &credential)
		if err == nil {
			return c.Install(credential)
		}
		var refusal *HostAPIError
		if errors.As(err, &refusal) && refusal.Status < 500 && refusal.Status != 429 {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(attempt+1) * time.Second):
		}
	}
	return err
}

func (c *HostClient) Renew(ctx context.Context, ttl time.Duration) error {
	return c.call(ctx, "POST", "/renew", c.Credential().Token, map[string]any{"ttl_ms": ttl.Milliseconds()}, nil)
}
func (c *HostClient) Commands(ctx context.Context) ([]appdir.HostAssignment, error) {
	var a []appdir.HostAssignment
	err := c.call(ctx, "GET", "/commands", c.Credential().Token, nil, &a)
	if len(a) > 1024 {
		return nil, errors.New("host command bound exceeded")
	}
	return a, err
}
func (c *HostClient) Delegate(ctx context.Context, a appdir.HostAssignment) (HostDelegation, error) {
	credential := c.Credential()
	if a.Host != c.host || a.HostEpoch != credential.HostEpoch {
		return HostDelegation{}, errors.New("stale host assignment")
	}
	var result HostDelegation
	err := c.call(ctx, "POST", "/assignments/"+url.PathEscape(a.Allocation)+"/delegate", credential.Token, map[string]any{"epoch": a.Epoch}, &result)
	if err == nil && !result.Plan.Assignment.SameReservation(a) {
		return HostDelegation{}, errors.New("delegation differs from assignment")
	}
	return result, err
}

// ValidateHostDelegation is repeated at the execution boundary, before pulls or
// artifact fetches. Enrollment and all existing revision gates remain required.
func ValidateHostDelegation(d HostDelegation, host appdir.HostCredential) (appspec.Spec, error) {
	p := d.Plan
	a := p.Assignment
	if a.ValidateReservation() != nil || a.Host != host.Member.ID || a.HostEpoch != host.HostEpoch || p.PrivateHost != host.PrivateHost || d.Credential.RouteHost != host.PrivateHost || len(d.Credential.Token) != 67 || !strings.HasPrefix(d.Credential.Token, "aw_") || p.Organization == "" || p.App == "" || p.Revision == "" || p.Image == nil {
		return appspec.Spec{}, errors.New("invalid host delegation identity")
	}
	spec, err := appspec.Parse(p.Spec)
	if err != nil {
		return spec, err
	}
	digest, err := spec.Digest()
	if err != nil || digest != p.SpecSHA256 || spec.Name != p.App || spec.GPU.Count != len(a.Devices) || spec.Protocol == "webrtc" || p.Image.ValidateFor(spec.Image) != nil {
		return spec, errors.New("delegation differs from pinned revision")
	}
	assignedGPU := appspec.GPU{Type: p.Inventory.GPUType, Count: len(a.Devices)}
	if assignedGPU.Count == 0 {
		assignedGPU.Type = ""
	}
	if !spec.AllowsGPU(assignedGPU) {
		return spec, errors.New("delegated devices do not satisfy revision GPU policy")
	}
	if spec.Resources != nil && (spec.Resources.CPUMilli != a.Resources.CPUMilli || spec.Resources.MemoryBytes != a.Resources.MemoryBytes || spec.Resources.DiskBytes != a.Resources.DiskBytes) {
		return spec, errors.New("delegation differs from resource request")
	}
	for _, id := range a.Devices {
		if _, ok := p.Inventory.IdleMemoryMiB[id]; !ok {
			return spec, errors.New("delegation device missing from attested inventory")
		}
	}
	return spec, nil
}
func (c *HostClient) Started(ctx context.Context, a appdir.HostAssignment) error {
	return c.call(ctx, "POST", "/started", c.Credential().Token, a, nil)
}
func (c *HostClient) Released(ctx context.Context, a appdir.HostAssignment, result appdir.HostCleanupResult) error {
	return c.call(ctx, "POST", "/released", c.Credential().Token, map[string]any{"assignment": a, "cleanup": result}, nil)
}

// DeviceClears lists this host's GPUs an operator is returning to service (Plan 38 M7).
func (c *HostClient) DeviceClears(ctx context.Context) ([]string, error) {
	var out struct {
		Devices []string `json:"devices"`
	}
	err := c.call(ctx, "GET", "/device-clears", c.Credential().Token, nil, &out)
	return out.Devices, err
}

// ConfirmDeviceClears returns those GPUs to service once this host no longer excuses them.
func (c *HostClient) ConfirmDeviceClears(ctx context.Context, devices []string) ([]string, error) {
	var out struct {
		Cleared []string `json:"cleared"`
	}
	err := c.call(ctx, "POST", "/device-clears", c.Credential().Token, map[string]any{"devices": devices}, &out)
	return out.Cleared, err
}

// ReportDeviceFaults tells the control plane which GPUs of this host faulted (Plan 38 M4).
func (c *HostClient) ReportDeviceFaults(ctx context.Context, faults []appdir.HostDeviceFault) error {
	return c.call(ctx, "POST", "/device-faults", c.Credential().Token, map[string]any{"faults": faults}, nil)
}

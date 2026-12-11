package digitaloceanprov

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/provider/conformance"
	"github.com/semaphoreinf/platform/pkg/provider/workerboot"
	"github.com/semaphoreinf/platform/pkg/provisioning"
)

func testProfile() Profile {
	p := Profile{Account: "account-0123456789abcdef", Region: "nyc2", Size: "gpu-h100x1-80gb", Image: 42, VPC: "00000000-0000-0000-0000-000000000001", Firewall: "00000000-0000-0000-0000-000000000002", GPU: appspec.GPU{Type: "H100", Count: 1}, Config: workerboot.Config{ControlURL: "https://api.example.test", AgentPath: "/opt/semaphore/sema-app", AgentSHA256: strings.Repeat("a", 64), GPUProfilePath: "/etc/semaphore/gpu-profile.json", GPUProfileSHA256: strings.Repeat("b", 64), AppPort: 18080, IngressPort: 18443}}
	p.GPUQuota = &provisioning.QuotaEvidence{Account: p.Account, GPUType: p.GPU.Type, Limit: 3, ObservedAt: time.Now().Add(-time.Minute), ExpiresAt: time.Now().Add(time.Hour), ReceiptSHA256: strings.Repeat("c", 64)}
	return p
}

type recorded struct {
	t            *testing.T
	l            *Launcher
	req          appdir.CreateRequest
	nodes        map[int64]droplet
	seq          int64
	fault        map[conformance.Fault]bool
	paged        bool
	wrongAccount bool
	refuse       int
}

func fixture(t *testing.T) *recorded {
	f := &recorded{t: t, nodes: map[int64]droplet{}, fault: map[conformance.Fault]bool{}}
	var err error
	f.l, err = New(testProfile(), func(context.Context) (string, error) { return "provider-token-fixture", nil }, []byte(strings.Repeat("k", 32)), f)
	if err != nil {
		t.Fatal(err)
	}
	f.req = conformance.PreparedRequest(t, "../../../apps/examples/echo.json", f.l.profile.GPU)
	return f
}
func (f *recorded) Adapter() conformance.Machine  { return f.l }
func (f *recorded) Request() appdir.CreateRequest { return f.req }
func (f *recorded) Inject(v conformance.Fault) {
	if v == conformance.PagedListing {
		f.paged = true
	} else {
		f.fault[v] = true
	}
}
func (f *recorded) OpaqueCreateRefusals() bool { return true }
func (f *recorded) Machines() int              { return len(f.nodes) }
func (f *recorded) DetachedChildren() bool     { return false }
func (f *recorded) UnknownRef() string         { return "99999" }
func (f *recorded) Settle() {
	for id, d := range f.nodes {
		if d.Status == "off" {
			delete(f.nodes, id)
		}
	}
}
func (f *recorded) AddForeign() {
	for i := 0; i < 2; i++ {
		f.seq++
		f.nodes[f.seq] = droplet{ID: f.seq, Name: "foreign", Status: "active", Tags: []string{f.l.tag("cluster", "foreign")}}
	}
}
func (f *recorded) reply(code int, value any) (*http.Response, error) {
	raw, _ := json.Marshal(value)
	return &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(string(raw)))}, nil
}
func (f *recorded) RoundTrip(r *http.Request) (*http.Response, error) {
	f.t.Helper()
	if r.URL.Scheme != "https" || r.URL.Host != "api.digitalocean.com" || r.Header.Get("Authorization") != "Bearer provider-token-fixture" {
		f.t.Fatal("wrong provider endpoint or credential")
	}
	path := r.URL.Path
	q := r.URL.Query()
	if path == "/v2/account" {
		account := f.l.profile.Account
		if f.wrongAccount {
			account = "other-account-0123456789"
		}
		return f.reply(200, map[string]any{"account": map[string]any{"uuid": account, "status": "active", "droplet_limit": 5}})
	}
	if path == "/v2/firewalls/"+f.l.profile.Firewall {
		return f.reply(200, map[string]any{"firewall": map[string]any{"id": f.l.profile.Firewall, "status": "succeeded", "tags": []string{f.l.tag("profile", f.l.profile.ID())}, "inbound_rules": []any{}}})
	}
	if path == "/v2/images/42" {
		return f.reply(200, map[string]any{"image": map[string]any{"id": 42, "public": false, "status": "available", "regions": []string{f.l.profile.Region}}})
	}
	if path == "/v2/sizes" {
		return f.reply(200, map[string]any{"sizes": []any{map[string]any{"slug": f.l.profile.Size, "available": true, "regions": []string{f.l.profile.Region}}}})
	}
	if path == "/v2/droplets" && r.Method == "GET" {
		items := []droplet{}
		for _, d := range f.nodes {
			if tag := q.Get("tag_name"); tag != "" && !slices.Contains(d.Tags, tag) {
				continue
			}
			items = append(items, d)
		}
		sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
		total := len(items)
		next := ""
		if f.paged && total > 0 && q.Get("page") == "1" {
			items = nil
			query := r.URL.Query()
			query.Set("page", "2")
			next = "https://api.digitalocean.com/v2/droplets?" + query.Encode()
		}
		return f.reply(200, map[string]any{"droplets": items, "meta": map[string]int{"total": total}, "links": map[string]any{"pages": map[string]string{"next": next}}})
	}
	if path == "/v2/droplets" && r.Method == "POST" {
		if f.fault[conformance.RefuseInvalidProfile] {
			return f.reply(400, map[string]string{"id": "bad_request"})
		}
		if f.refuse != 0 {
			return f.reply(f.refuse, map[string]string{"id": "unprocessable_entity", "message": "fixture quota refusal"})
		}
		var body struct {
			Name, Region, Size, VPC, UserData string
			Image                             int64
			Tags                              []string
			Public                            bool `json:"public_networking"`
		}
		raw, _ := io.ReadAll(r.Body)
		var fields map[string]json.RawMessage
		_ = json.Unmarshal(raw, &fields)
		_ = json.Unmarshal(raw, &body)
		_ = json.Unmarshal(fields["vpc_uuid"], &body.VPC)
		_ = json.Unmarshal(fields["user_data"], &body.UserData)
		if body.Public || string(fields["public_networking"]) != "false" || body.Image != f.l.profile.Image || body.VPC != f.l.profile.VPC || !strings.Contains(body.UserData, "metadata/v1/id") || !strings.Contains(body.UserData, "--worker-path link") || strings.Contains(body.UserData, "provider-token-fixture") {
			f.t.Fatal("unsafe Droplet create")
		}
		f.seq++
		d := droplet{ID: f.seq, Name: body.Name, Status: "active", Image: image{ID: body.Image}, Size: body.Size, VPC: body.VPC, Tags: body.Tags}
		d.Region.Slug = body.Region
		d.Networks.V4 = []struct {
			IP   string `json:"ip_address"`
			Type string
		}{{IP: "10.1.2.3", Type: "private"}}
		f.nodes[d.ID] = d
		if f.fault[conformance.LostCreateReply] {
			delete(f.fault, conformance.LostCreateReply)
			return nil, errors.New("reply lost after create")
		}
		return f.reply(202, map[string]any{"droplet": d})
	}
	if strings.HasPrefix(path, "/v2/droplets/") {
		id, _ := strconv.ParseInt(strings.TrimPrefix(path, "/v2/droplets/"), 10, 64)
		d, ok := f.nodes[id]
		if !ok {
			return f.reply(404, map[string]string{"id": "not_found"})
		}
		switch r.Method {
		case "GET":
			return f.reply(200, map[string]any{"droplet": d})
		case "DELETE":
			if f.fault[conformance.SlowTermination] {
				d.Status = "off"
				f.nodes[id] = d
			} else {
				delete(f.nodes, id)
			}
			return f.reply(204, nil)
		}
	}
	f.t.Fatalf("unexpected fake API %s %s", r.Method, r.URL)
	return nil, nil
}
func TestDigitalOceanConformance(t *testing.T) {
	conformance.Run(t, func(t *testing.T) conformance.Fixture { return fixture(t) })
}
func TestDigitalOceanGenericRefusalIsDefiniteButServerFailureIsAmbiguous(t *testing.T) {
	for _, code := range []int{422, 500} {
		f := fixture(t)
		f.refuse = code
		_, err := f.l.CreatePreparedRevision(t.Context(), f.req)
		got := appdir.ClassifyProviderCreate(err)
		if code == 422 && got != appdir.ProviderCreateRejected || code == 500 && got != appdir.ProviderCreateAmbiguous || f.Machines() != 0 {
			t.Fatalf("%d reason=%s", code, got)
		}
	}
}
func TestDigitalOceanIdentityAndQuotaRefuseWrongScopeAndMissingGPUProof(t *testing.T) {
	f := fixture(t)
	facts, err := f.l.ObserveSupply(t.Context())
	if err != nil || facts.Account != provisioning.Ready || facts.Image != provisioning.Ready || facts.Quota != provisioning.Ready || facts.AvailableMachines != 3 {
		t.Fatalf("facts %+v %v", facts, err)
	}
	f.l.profile.GPUQuota = nil
	facts, err = f.l.ObserveSupply(t.Context())
	if err != nil || facts.Quota != provisioning.Unknown {
		t.Fatalf("generic quota became GPU authorization %+v %v", facts, err)
	}
	result, err := f.l.CreatePreparedRevision(t.Context(), f.req)
	if err != nil {
		t.Fatal(err)
	}
	q := appdir.WorkerChallenge{Allocation: f.req.AllocationID, ProviderRef: result.Ref, ProfileID: f.l.profile.ID(), ExpiresAt: time.Now().Add(time.Minute)}
	proof := workerboot.Prove(workerboot.Credential(f.l.key, "digitalocean", f.l.profile.ID(), q.Allocation), q)
	if route, err := f.l.VerifyWorker(t.Context(), q, proof); err != nil || route.Host != "10.1.2.3" || route.Public {
		t.Fatalf("route %+v %v", route, err)
	}
	d := f.nodes[1]
	d.Image.ID = 43
	f.nodes[1] = d
	if _, err := f.l.VerifyWorker(t.Context(), q, proof); err == nil {
		t.Fatal("wrong image accepted")
	}
	f.wrongAccount = true
	if _, _, err := f.l.InspectRef(t.Context(), "99999"); err == nil {
		t.Fatal("wrong account became authoritative absence")
	}
}

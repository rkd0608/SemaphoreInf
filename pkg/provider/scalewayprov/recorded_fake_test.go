package scalewayprov

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/provider/conformance"
	"github.com/semaphoreinf/platform/pkg/provider/workerboot"
)

func testUUID(n int) string { return fmt.Sprintf("00000000-0000-0000-0000-%012d", n) }
func testProfile() Profile {
	return Profile{Organization: testUUID(1), Project: testUUID(2), Zone: "fr-par-2", Image: testUUID(3), Type: "H100-1-80G", PrivateNetwork: testUUID(4), SecurityGroup: testUUID(5), DiskGiB: 100, GPU: appspec.GPU{Type: "H100", Count: 1}, QuotaName: "instance-h100", Config: workerboot.Config{ControlURL: "https://api.example.test", AgentPath: "/opt/semaphore/sema-app", AgentSHA256: strings.Repeat("a", 64), GPUProfilePath: "/etc/semaphore/gpu-profile.json", GPUProfileSHA256: strings.Repeat("b", 64), AppPort: 18080, IngressPort: 18443}}
}

type recorded struct {
	t       *testing.T
	l       *Launcher
	req     appdir.CreateRequest
	servers map[string]server
	seq     int
	fault   map[conformance.Fault]bool
	paged   bool
}

func fixture(t *testing.T) *recorded {
	f := &recorded{t: t, servers: map[string]server{}, fault: map[conformance.Fault]bool{}}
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
func (f *recorded) Machines() int          { return len(f.servers) }
func (f *recorded) DetachedChildren() bool { return false }
func (f *recorded) UnknownRef() string     { return testUUID(999) }
func (f *recorded) Settle() {
	for id, s := range f.servers {
		if s.State == "stopping" {
			delete(f.servers, id)
		}
	}
}
func (f *recorded) AddForeign() {
	for i := 0; i < 2; i++ {
		f.seq++
		f.servers[testUUID(100+f.seq)] = server{ID: testUUID(100 + f.seq), Project: f.l.profile.Project, Organization: f.l.profile.Organization, Zone: f.l.profile.Zone, State: "running", Tags: []string{f.l.tag("cluster", "foreign"), f.l.tag("allocation", "foreign")}}
	}
}
func (f *recorded) reply(status int, value any, total string) (*http.Response, error) {
	raw, _ := json.Marshal(value)
	h := http.Header{}
	if total != "" {
		h.Set("X-Total-Count", total)
	}
	return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(string(raw)))}, nil
}
func (f *recorded) RoundTrip(r *http.Request) (*http.Response, error) {
	f.t.Helper()
	if r.URL.Scheme != "https" || r.URL.Host != "api.scaleway.com" || r.Header.Get("X-Auth-Token") != "provider-token-fixture" {
		f.t.Fatal("wrong provider endpoint or authentication")
	}
	path := strings.TrimPrefix(r.URL.Path, f.l.base())
	if path == "/security_groups/"+f.l.profile.SecurityGroup {
		return f.reply(200, map[string]any{"security_group": map[string]any{"id": f.l.profile.SecurityGroup, "project": f.l.profile.Project, "organization": f.l.profile.Organization, "inbound_default_policy": "drop", "stateful": true}}, "")
	}
	if path == "/security_groups/"+f.l.profile.SecurityGroup+"/rules" {
		return f.reply(200, map[string]any{"rules": []any{}}, "0")
	}
	q := r.URL.Query()
	if r.Method == "GET" && path == "/servers" {
		items := []server{}
		for _, s := range f.servers {
			tag := q.Get("tags")
			if tag != "" && !slices.Contains(s.Tags, tag) {
				continue
			}
			items = append(items, s)
		}
		sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
		total := fmt.Sprint(len(items))
		if f.paged && len(items) > 0 && q.Get("page") == "1" {
			items = nil
		}
		return f.reply(200, map[string]any{"servers": items}, total)
	}
	if r.Method == "POST" && path == "/servers" {
		for _, fc := range []struct {
			fault conformance.Fault
			code  string
		}{{conformance.RefuseCapacity, "out_of_stock"}, {conformance.RefuseQuota, "quotas_exceeded"}, {conformance.RefuseInvalidProfile, "invalid_arguments"}} {
			if f.fault[fc.fault] {
				delete(f.fault, fc.fault)
				return f.reply(400, map[string]string{"type": fc.code}, "")
			}
		}
		var body struct {
			Name, Project, Type, Image, Group string
			Tags                              []string
			DynamicIP                         bool `json:"dynamic_ip_required"`
		}
		raw, _ := io.ReadAll(r.Body)
		var fields map[string]json.RawMessage
		_ = json.Unmarshal(raw, &fields)
		_ = json.Unmarshal(raw, &body)
		_ = json.Unmarshal(fields["commercial_type"], &body.Type)
		_ = json.Unmarshal(fields["security_group"], &body.Group)
		if body.DynamicIP || body.Image != f.l.profile.Image || body.Group != f.l.profile.SecurityGroup {
			f.t.Fatal("unpinned or public VM create")
		}
		f.seq++
		id := testUUID(100 + f.seq)
		s := server{ID: id, Name: body.Name, Project: body.Project, Organization: f.l.profile.Organization, Zone: f.l.profile.Zone, State: "stopped", Type: body.Type, Tags: body.Tags, Image: image{ID: body.Image}}
		s.SecurityGroup.ID = body.Group
		f.servers[id] = s
		return f.reply(201, map[string]any{"server": s}, "")
	}
	if r.Method == "GET" && path == "/volumes" {
		return f.reply(200, map[string]any{"volumes": []volume{}}, "0")
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) >= 2 && parts[0] == "servers" {
		id := parts[1]
		s, ok := f.servers[id]
		if !ok {
			return f.reply(404, map[string]string{"type": "not_found"}, "")
		}
		if len(parts) == 2 && r.Method == "GET" {
			return f.reply(200, map[string]any{"server": s}, "")
		}
		if len(parts) == 4 && parts[2] == "user_data" {
			raw, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(raw), "--worker-path link") || !strings.Contains(string(raw), "--gpu-profile") || strings.Contains(string(raw), "provider-token-fixture") {
				f.t.Fatal("unsafe bootstrap")
			}
			return f.reply(204, nil, "")
		}
		if len(parts) == 3 && parts[2] == "private_nics" {
			s.NICs = []privateNIC{{ID: testUUID(600), Network: f.l.profile.PrivateNetwork, Server: id, IPs: []string{testUUID(601)}}}
			f.servers[id] = s
			return f.reply(201, map[string]any{}, "")
		}
		if len(parts) == 3 && parts[2] == "action" {
			var body struct{ Action string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			switch body.Action {
			case "poweron":
				s.State = "running"
				f.servers[id] = s
				if f.fault[conformance.LostCreateReply] {
					delete(f.fault, conformance.LostCreateReply)
					return nil, errors.New("reply lost after poweron")
				}
			case "terminate":
				if f.fault[conformance.SlowTermination] {
					s.State = "stopping"
					f.servers[id] = s
				} else {
					delete(f.servers, id)
				}
			default:
				f.t.Fatal("unexpected action")
			}
			return f.reply(202, map[string]any{}, "")
		}
	}
	if strings.HasPrefix(r.URL.Path, "/ipam/v1/") {
		return f.reply(200, map[string]any{"id": testUUID(601), "address": "10.1.2.3/32", "project_id": f.l.profile.Project, "source": map[string]string{"private_network_id": f.l.profile.PrivateNetwork}, "resource": map[string]string{"id": testUUID(600), "type": "instance_private_nic"}}, "")
	}
	f.t.Fatalf("unexpected fake API call %s %s", r.Method, r.URL)
	return nil, nil
}
func TestScalewayConformance(t *testing.T) {
	conformance.Run(t, func(t *testing.T) conformance.Fixture { return fixture(t) })
}
func TestScalewayIdentityRefusesTamperedImageNetworkAndAllocation(t *testing.T) {
	f := fixture(t)
	result, err := f.l.CreatePreparedRevision(t.Context(), f.req)
	if err != nil {
		t.Fatal(err)
	}
	q := appdir.WorkerChallenge{Allocation: f.req.AllocationID, ProviderRef: result.Ref, ProfileID: f.l.profile.ID(), ExpiresAt: time.Now().Add(time.Minute)}
	proof := workerboot.Prove(workerboot.Credential(f.l.key, "scaleway", f.l.profile.ID(), q.Allocation), q)
	if route, err := f.l.VerifyWorker(t.Context(), q, proof); err != nil || route.Host != "10.1.2.3" || route.Public {
		t.Fatalf("route %+v %v", route, err)
	}
	original := f.servers[result.Ref]
	for _, mutate := range []func(*server){func(s *server) { s.Image.ID = testUUID(900) }, func(s *server) { s.NICs = []privateNIC{} }, func(s *server) { s.Tags = []string{f.l.tag("allocation", "other")} }, func(s *server) { s.PublicIPs = []json.RawMessage{json.RawMessage(`{}`)} }} {
		s := original
		mutate(&s)
		f.servers[result.Ref] = s
		if _, err := f.l.VerifyWorker(t.Context(), q, proof); err == nil {
			t.Fatal("tampered worker accepted")
		}
	}
}

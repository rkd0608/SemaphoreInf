package crusoeprov

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

const (
	hostImage  = "44444444-4444-4444-8444-444444444444"
	hostNet    = "55555555-5555-4555-8555-555555555555"
	hostSubnet = "66666666-6666-4666-8666-666666666666"
	hostIB     = "77777777-7777-4777-8777-777777777777"
	hostOp     = "88888888-8888-4888-8888-888888888888"
)

// crusoeFake is a recorded-shape fake of the documented v1 VM endpoints (docs.crusoe.ai/api,
// createInstance, deleteInstance, getInstance, listInstances, operations). It holds VMs by ID.
type crusoeFake struct {
	mu                     sync.Mutex
	t                      *testing.T
	vms                    map[string]map[string]any
	posts, deletes         int
	lastPost               map[string]any
	lostReply, publicIP    bool
	refuse                 int
	opState                string
	supplyQuota, supplyCap string
	next                   int
}

func newCrusoeFake(t *testing.T) *crusoeFake {
	return &crusoeFake{t: t, vms: map[string]map[string]any{}, opState: "IN_PROGRESS", supplyQuota: `"max":"8","used":"0","available":"8"`, supplyCap: `"quantity":1`}
}

func (f *crusoeFake) addVM(name, product string, public bool, dataDisk bool) string {
	f.next++
	id := fmt.Sprintf("99999999-9999-4999-8999-%012d", f.next)
	ip := map[string]any{"private_ipv4": map[string]any{"address": "10.0.0." + fmt.Sprint(f.next)}, "public_ipv4": nil}
	if public {
		ip["public_ipv4"] = map[string]any{"address": "203.0.113.9", "id": hostOp, "type": "dynamic"}
	}
	disks := []any{map[string]any{"id": fmt.Sprintf("aaaaaaaa-aaaa-4aaa-8aaa-%012d", f.next), "location": "us-east1-a", "attachment_type": "os", "mode": "read-write", "size": "128GiB"}}
	if dataDisk {
		disks = append(disks, map[string]any{"id": fmt.Sprintf("bbbbbbbb-bbbb-4bbb-8bbb-%012d", f.next), "location": "us-east1-a", "attachment_type": "data", "mode": "read-write", "size": "1TiB"})
	}
	f.vms[id] = map[string]any{"id": id, "project_id": project, "name": name, "location": "us-east1-a", "type": product, "state": "STATE_RUNNING",
		"disks": disks, "network_interfaces": []any{map[string]any{"id": hostOp, "network": hostNet, "subnet": hostSubnet, "interface_type": "ethernet", "ips": []any{ip}}}}
	return id
}

func (f *crusoeFake) operation() string {
	completed := ""
	if f.opState != "IN_PROGRESS" {
		completed = "2026-12-16T10:01:00Z"
	}
	return fmt.Sprintf(`{"operation_id":%q,"state":%q,"started_at":"2026-12-16T10:00:00Z","completed_at":%q,"metadata":"{}","result":"{}"}`, strings.ToUpper(hostOp), f.opState, completed)
}

func (f *crusoeFake) client() *Client {
	c, err := NewClient(fixture, transport(func(r *http.Request) (*http.Response, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		status, body := 200, ""
		vms := "/v1/projects/" + project + "/compute/vms/instances"
		switch {
		case r.Method == "GET" && r.URL.Path == "/v1/organizations/projects":
			body = fmt.Sprintf(`{"items":[{"id":%q,"organization_id":%q}]}`, project, organization)
		case r.Method == "GET" && r.URL.Path == "/v1/projects/"+project+"/compute/vms/types":
			body = `{"items":[{"product_name":"h100-80gb-sxm-ib.8x","num_gpu":"8","gpu_type":"H100-SXM-80GB","cpu_cores":"176","memory_gb":"960","disk_gb":"1920"}]}`
		case r.Method == "GET" && r.URL.Path == "/v1/capacities":
			body = `{"items":[{"type":"h100-80gb-sxm-ib.8x","location":"us-east1-a","num_slices":2,"quota_type":"h100",` + f.supplyCap + `}]}`
		case r.Method == "GET" && r.URL.Path == "/v1/projects/"+project+"/quotas":
			body = `{"quotas":[{"type":"h100","usage_tracking":"QUOTA_USAGE_TRACKING_CENTRAL",` + f.supplyQuota + `}]}`
		case r.Method == "GET" && r.URL.Path == vms:
			items := []any{}
			for _, v := range f.vms {
				items = append(items, v)
			}
			raw, _ := json.Marshal(map[string]any{"items": items, "next_page_token": ""})
			body = string(raw)
		case r.Method == "POST" && r.URL.Path == vms:
			f.posts++
			var req map[string]any
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				f.t.Fatal(err)
			}
			f.lastPost = req
			if f.refuse != 0 {
				status = f.refuse
				break
			}
			f.addVM(req["name"].(string), req["type"].(string), f.publicIP, false)
			if f.lostReply {
				status = 503
				break
			}
			body = `{"operation":` + f.operation() + `}`
		case r.Method == "GET" && r.URL.Path == vms+"/operations/"+hostOp:
			body = f.operation()
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, vms+"/"):
			v, ok := f.vms[strings.TrimPrefix(r.URL.Path, vms+"/")]
			if !ok {
				status = 404
				break
			}
			raw, _ := json.Marshal(v)
			body = string(raw)
		case r.Method == "DELETE" && strings.HasPrefix(r.URL.Path, vms+"/"):
			f.deletes++
			delete(f.vms, strings.TrimPrefix(r.URL.Path, vms+"/"))
			body = `{"operation":` + f.operation() + `}`
		default:
			f.t.Fatalf("unexpected Crusoe call %s %s", r.Method, r.URL.Path)
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
	}))
	if err != nil {
		f.t.Fatal(err)
	}
	return c
}

func hostProfileFixture() HostProfile {
	return HostProfile{
		Target:       HostTarget{organization, project, "us-east1-a", "h100-80gb-sxm-ib.8x", "H100-SXM-80GB", 8},
		AppGPUType:   "H100",
		CustomImage:  hostImage,
		Network:      hostNet,
		Subnet:       hostSubnet,
		IBPartition:  hostIB,
		SSHPublicKey: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOperatorBreakGlassKeyFixture0000000000000000",
	}
}

func hostFor(a *HostAdapter, state string) appdir.WorkerHost {
	profile, placement := a.profile.Identity()
	return appdir.WorkerHost{Spec: appdir.HostSpec{ID: "host-" + strings.Repeat("ab", 24), Pool: "pool", Organization: "org", Provider: "crusoe", Profile: profile, Placement: placement, GPUType: "H100", GPUs: 8}, Epoch: 1, State: state}
}

func adapterFixture(t *testing.T, proof func(context.Context) error) (*HostAdapter, *crusoeFake) {
	t.Helper()
	f := newCrusoeFake(t)
	startup := func(h appdir.WorkerHost) (string, error) {
		return "#!/bin/sh\nexec /opt/semaphore/boot " + h.Spec.ID + "\n", nil
	}
	a, err := NewHostAdapter(f.client(), hostProfileFixture(), startup, proof)
	if err != nil {
		t.Fatal(err)
	}
	return a, f
}

var _ appdir.HostMachineAdapter = (*HostAdapter)(nil)

// ADR-138: no boot-image proof, no launch. With a proof, a launch still needs the exact whole
// machine, quota for one more VM and stock that is not denied.
func TestHostAdapterRefusesLaunchWithoutImageProofOrSupply(t *testing.T) {
	a, f := adapterFixture(t, nil)
	h := hostFor(a, "intent")
	if err := a.ValidateLaunch(t.Context(), h.Spec); err == nil || !strings.Contains(err.Error(), "boot-image") {
		t.Fatal("launch allowed without boot-image provenance", err)
	}
	if f.posts != 0 {
		t.Fatal("validation created a VM")
	}
	proven := func(context.Context) error { return nil }
	a, f = adapterFixture(t, proven)
	if err := a.ValidateLaunch(t.Context(), h.Spec); err != nil {
		t.Fatal(err)
	}
	half := h.Spec
	half.GPUs = 4
	other := h.Spec
	other.Profile = "crusoe:other"
	for name, spec := range map[string]appdir.HostSpec{"half the machine": half, "another profile": other} {
		if err := a.ValidateLaunch(t.Context(), spec); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	f.supplyQuota = `"max":"8","used":"7","available":"1"`
	if err := a.ValidateLaunch(t.Context(), h.Spec); err == nil {
		t.Fatal("launch allowed without quota for a whole VM")
	}
	f.supplyQuota, f.supplyCap = `"max":"8","used":"0","available":"8"`, `"quantity":0`
	if err := a.ValidateLaunch(t.Context(), h.Spec); err == nil {
		t.Fatal("launch allowed with stock denied")
	}
	a, _ = adapterFixture(t, func(context.Context) error { return errors.New("image digest differs") })
	if err := a.ValidateLaunch(t.Context(), h.Spec); err == nil {
		t.Fatal("launch allowed with a failed boot-image proof")
	}
}

func TestHostAdapterCreatesOnePrivateNamedVMAndAdoptsIt(t *testing.T) {
	a, f := adapterFixture(t, func(context.Context) error { return nil })
	h := hostFor(a, "unknown")
	receipt, err := a.CreateHost(t.Context(), h)
	if err != nil || !strings.EqualFold(receipt.Operation, hostOp) {
		t.Fatal(receipt, err)
	}
	p := f.lastPost
	if p["name"] != HostVMName(h.Spec.ID) || p["type"] != "h100-80gb-sxm-ib.8x" || p["location"] != "us-east1-a" || p["custom_image"] != hostImage || p["image"] != nil || p["ssh_public_key"] == "" || !strings.Contains(p["startup_script"].(string), h.Spec.ID) {
		t.Fatalf("create request %v", p)
	}
	nics := p["network_interfaces"].([]any)
	nic := nics[0].(map[string]any)
	if len(nics) != 1 || nic["network"] != hostNet || nic["subnet"] != hostSubnet || nic["ips"] != nil {
		t.Fatalf("create asked for more than one private NIC: %v", nics)
	}
	if hca := p["host_channel_adapters"].([]any); len(hca) != 1 || hca[0].(map[string]any)["ib_partition_id"] != hostIB {
		t.Fatalf("infiniband partition %v", hca)
	}
	got, err := a.ObserveHost(t.Context(), h)
	profile, placement := a.profile.Identity()
	if err != nil || len(got) != 1 || got[0].Host != h.Spec.ID || got[0].Profile != profile || got[0].Placement != placement || got[0].Ref == "" {
		t.Fatal(got, err)
	}
	if receipt, err := a.CreateHost(t.Context(), h); err != nil || receipt.Operation != "" || f.posts != 1 {
		t.Fatal("a repeated create made a second VM", receipt, err, f.posts)
	}
}

// A reply lost after the provider created the VM is not absence: the VM is found by its name
// and never created twice. A clear refusal is reported and leaves nothing behind.
func TestHostAdapterFindsALostReplyAndReportsRefusals(t *testing.T) {
	a, f := adapterFixture(t, func(context.Context) error { return nil })
	h := hostFor(a, "unknown")
	f.lostReply = true
	if _, err := a.CreateHost(t.Context(), h); err == nil {
		t.Fatal("lost reply reported as success")
	}
	if got, err := a.ObserveHost(t.Context(), h); err != nil || len(got) != 1 {
		t.Fatal("lost-reply VM not found", got, err)
	}
	if _, err := a.CreateHost(t.Context(), h); err != nil || f.posts != 1 {
		t.Fatal("lost reply led to a second create", err, f.posts)
	}
	a, f = adapterFixture(t, func(context.Context) error { return nil })
	f.refuse = 403
	var api *APIError
	if _, err := a.CreateHost(t.Context(), h); !errors.As(err, &api) || api.Status != 403 {
		t.Fatal(err)
	}
	if got, err := a.ObserveHost(t.Context(), h); err != nil || len(got) != 0 {
		t.Fatal(got, err)
	}
	if _, err := a.CreateHost(t.Context(), hostFor(a, "intent")); err == nil {
		t.Fatal("create without the durable issued marker")
	}
}

func TestHostAdapterRefusesForeignPublicOrDuplicateVMs(t *testing.T) {
	a, f := adapterFixture(t, func(context.Context) error { return nil })
	h := hostFor(a, "unknown")
	name := HostVMName(h.Spec.ID)
	h.Operation = strings.ToUpper(hostOp)
	if got, err := a.ObserveHost(t.Context(), h); err != nil || len(got) != 0 {
		t.Fatal("an in-progress create with no VM yet must be unknown", got, err)
	}
	f.opState = "FAILED"
	if _, err := a.ObserveHost(t.Context(), h); err == nil {
		t.Fatal("failed create reported as pending")
	}
	f.opState = "IN_PROGRESS"
	for label, setup := range map[string]func(){
		"another product under our name": func() { f.addVM(name, "a100-80gb-sxm-ib.8x", false, false) },
		"a public address":               func() { f.addVM(name, "h100-80gb-sxm-ib.8x", true, false) },
		"two VMs with our name": func() {
			f.addVM(name, "h100-80gb-sxm-ib.8x", false, false)
			f.addVM(name, "h100-80gb-sxm-ib.8x", false, false)
		},
	} {
		f.vms = map[string]map[string]any{}
		setup()
		if got, err := a.ObserveHost(t.Context(), h); err == nil {
			t.Errorf("%s adopted: %v", label, got)
		}
	}
	f.vms = map[string]map[string]any{}
	f.addVM("someone-else", "h100-80gb-sxm-ib.8x", false, false)
	if _, err := a.CreateHost(t.Context(), h); err != nil || f.posts != 1 {
		t.Fatal("an unrelated VM blocked or doubled the create", err, f.posts)
	}
}

// Termination deletes only the VM this host created: same name, project, product and
// location, and no disks beyond its own boot disk. Anything else is left for an operator.
func TestHostAdapterTerminatesOnlyItsOwnVM(t *testing.T) {
	a, f := adapterFixture(t, func(context.Context) error { return nil })
	h := hostFor(a, "ready")
	h.Ref = f.addVM("someone-else", "h100-80gb-sxm-ib.8x", false, false)
	if _, err := a.TerminateHost(t.Context(), h); err == nil {
		t.Fatal("deleted a VM with another name")
	}
	h.Ref = f.addVM(HostVMName(h.Spec.ID), "h100-80gb-sxm-ib.8x", false, true)
	if _, err := a.TerminateHost(t.Context(), h); err == nil {
		t.Fatal("deleted a VM carrying an unknown data disk")
	}
	if f.deletes != 0 {
		t.Fatal("refused termination still deleted")
	}
	delete(f.vms, h.Ref)
	h.Ref = f.addVM(HostVMName(h.Spec.ID), "h100-80gb-sxm-ib.8x", false, false)
	op, err := a.TerminateHost(t.Context(), h)
	if err != nil || !strings.EqualFold(op, hostOp) || f.deletes != 1 {
		t.Fatal(op, err, f.deletes)
	}
	if _, ok := f.vms[h.Ref]; ok {
		t.Fatal("VM not deleted")
	}
	if _, err := a.TerminateHost(t.Context(), h); !errors.Is(err, ErrHostGone) || f.deletes != 1 {
		t.Fatal("a repeated delete after a lost reply is not settled as gone", err, f.deletes)
	}
}

// Review fix: a VM refused for a public address was never bound to the host, so it is found
// and deleted by name rather than left running; a VM not yet running is not adopted.
func TestHostAdapterDeletesARefusedPublicVMByName(t *testing.T) {
	a, f := adapterFixture(t, func(context.Context) error { return nil })
	h := hostFor(a, "unknown")
	f.publicIP = true
	if _, err := a.CreateHost(t.Context(), h); err != nil {
		t.Fatal(err)
	}
	if _, err := a.ObserveHost(t.Context(), h); err == nil {
		t.Fatal("public VM adopted")
	}
	if _, err := a.TerminateHost(t.Context(), h); err != nil || f.deletes != 1 || len(f.vms) != 0 {
		t.Fatal("refused VM left running", err, f.deletes)
	}
	f.publicIP = false
	f.addVM(HostVMName(h.Spec.ID), "h100-80gb-sxm-ib.8x", false, false)
	for _, v := range f.vms {
		v["state"] = "STATE_STOPPED"
	}
	if got, err := a.ObserveHost(t.Context(), h); err != nil || len(got) != 0 {
		t.Fatal("a VM that is not running was adopted", got, err)
	}
	unproven, _ := adapterFixture(t, nil)
	if _, err := unproven.CreateHost(t.Context(), hostFor(unproven, "unknown")); err == nil {
		t.Fatal("create without a boot-image proof")
	}
}

func TestHostProfileRefusesMutableImagesAndPartialMachines(t *testing.T) {
	if err := hostProfileFixture().Validate(); err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(*HostProfile){
		"image name with a tag": func(p *HostProfile) { p.CustomImage = "my-image:latest" },
		"no network":            func(p *HostProfile) { p.Network = "" },
		"no app GPU type":       func(p *HostProfile) { p.AppGPUType = "" },
		"multi-line key":        func(p *HostProfile) { p.SSHPublicKey += "\nssh-ed25519 AAAA" },
		"no key":                func(p *HostProfile) { p.SSHPublicKey = "" },
		"bad partition":         func(p *HostProfile) { p.IBPartition = "partition" },
		"no GPUs":               func(p *HostProfile) { p.Target.GPUs = 0 },
	} {
		p := hostProfileFixture()
		edit(&p)
		if p.Validate() == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if len(HostVMName("host-"+strings.Repeat("ab", 24))) > 63 {
		t.Fatal("VM name too long")
	}
}

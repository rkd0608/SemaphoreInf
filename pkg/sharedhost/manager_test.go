package sharedhost

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appapi"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

type fakeControl struct {
	mu                    sync.Mutex
	host                  appdir.HostCredential
	commands              []appdir.HostAssignment
	dispatchErr, renewErr error
	renewals              int
	released              chan string
	delegated             map[string]int
	plans                 map[string]appapi.HostDelegation
}

func (c *fakeControl) Credential() appdir.HostCredential { return c.host }
func (c *fakeControl) Renew(context.Context, time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.renewals++
	return c.renewErr
}
func (c *fakeControl) Commands(context.Context) ([]appdir.HostAssignment, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]appdir.HostAssignment(nil), c.commands...), c.dispatchErr
}
func (c *fakeControl) Delegate(_ context.Context, a appdir.HostAssignment) (appapi.HostDelegation, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.delegated[a.Allocation]++
	return c.plans[a.Allocation], nil
}
func (c *fakeControl) Released(_ context.Context, a appdir.HostAssignment, _ appdir.HostCleanupResult) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, v := range c.commands {
		if v.Allocation == a.Allocation {
			c.commands = append(c.commands[:i], c.commands[i+1:]...)
			break
		}
	}
	c.released <- a.Allocation
	return nil
}

type fakeRuntime struct {
	started, stopped chan string
	ready            bool
	cleanupErr       bool
	mu               sync.Mutex
	cleanups         int
}

func (r *fakeRuntime) Run(ctx context.Context, d appapi.HostDelegation) error {
	r.started <- d.Plan.Assignment.Allocation
	if r.ready {
		Ready(ctx)
		Ready(ctx)
	}
	<-ctx.Done()
	r.stopped <- d.Plan.Assignment.Allocation
	return nil
}
func (r *fakeRuntime) Cleanup(_ context.Context, a appdir.HostAssignment) (appdir.HostCleanupResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cleanups++
	if r.cleanupErr {
		return appdir.HostCleanupResult{}, errors.New("residue")
	}
	return appdir.HostCleanupResult{ContainerGone: true, AncillaryGone: true, NoGPUProcesses: true, GPUBaseline: true, ContainerName: a.ContainerName, Devices: a.Devices}, nil
}
func managerFixture(t *testing.T, n int) (*fakeControl, *fakeRuntime, Config) {
	t.Helper()
	c := &fakeControl{host: appdir.HostCredential{Member: appdir.Member{ID: "host-one", Kind: appdir.KindHost, Epoch: 1}, HostEpoch: 1, PrivateHost: "10.0.0.8"}, released: make(chan string, 16), delegated: map[string]int{}, plans: map[string]appapi.HostDelegation{}}
	raw := []byte(`{"name":"generic-app","image":"registry.test/app@sha256:` + strings.Repeat("a", 64) + `","command":["serve"],"port":8000,"protocol":"websocket","path":"/","health":{"path":"/health","startup_timeout_s":60},"gpu":{"count":0},"sessions_per_replica":1,"session":{"idle_timeout_s":30,"max_duration_s":60},"scaling":{"min_warm":0,"max_replicas":8}}`)
	spec, err := appspec.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	digest, _ := spec.Digest()
	for i := 0; i < n; i++ {
		a := appdir.HostAssignment{HostAssignmentRequest: appdir.HostAssignmentRequest{Host: "host-one", HostEpoch: 1, Allocation: fmt.Sprintf("alloc-%d", i), Resources: appdir.HostResources{CPUMilli: 1000, MemoryBytes: 1 << 30, DiskBytes: 2 << 30}, Port: 20000 + i*2, AppPort: 20001 + i*2}, Epoch: int64(i + 1), State: "pending", Devices: []string{}}
		rawName, _ := json.Marshal(struct {
			Request appdir.HostAssignmentRequest
			Epoch   int64
		}{a.HostAssignmentRequest, a.Epoch})
		hash := sha256.Sum256(rawName)
		a.ContainerName = "sema-a-" + hex.EncodeToString(hash[:])[:40]
		c.commands = append(c.commands, a)
		c.plans[a.Allocation] = appapi.HostDelegation{Plan: appdir.HostWorkPlan{Assignment: a, Organization: "org-one", App: spec.Name, Revision: "revision", SpecSHA256: digest, Spec: raw, Image: &appspec.ResolvedImage{Reference: spec.Image, ConfigDigest: "sha256:" + strings.Repeat("b", 64), Platform: appspec.ExactImagePlatform}, PrivateHost: c.host.PrivateHost}, Credential: appdir.WorkerCredential{Token: "aw_" + strings.Repeat("c", 64), RouteHost: c.host.PrivateHost}}
	}
	r := &fakeRuntime{started: make(chan string, 16), stopped: make(chan string, 16), ready: true}
	return c, r, Config{Control: c, Runtime: r, TTL: time.Second, Poll: 20 * time.Millisecond, CleanupTimeout: time.Second, StopTimeout: time.Second, MaxAssignments: 8, ParallelStarts: 2}
}
func receive(t *testing.T, ch <-chan string) string {
	t.Helper()
	select {
	case s := <-ch:
		return s
	case <-time.After(3 * time.Second):
		t.Fatal("supervisor timed out")
		return ""
	}
}

func TestManagerSiblingReleaseAndUnknownCleanupRetainReservation(t *testing.T) {
	c, r, cfg := managerFixture(t, 2)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg) }()
	a, b := receive(t, r.started), receive(t, r.started)
	if a == b {
		t.Fatal("duplicate start")
	}
	c.mu.Lock()
	c.dispatchErr = errors.New("controller adoption in progress")
	c.mu.Unlock()
	time.Sleep(70 * time.Millisecond)
	select {
	case <-r.stopped:
		t.Fatal("controller gap killed healthy workload")
	default:
	}
	r.mu.Lock()
	r.cleanupErr = true
	r.mu.Unlock()
	c.mu.Lock()
	c.dispatchErr = nil
	for i := range c.commands {
		if c.commands[i].Allocation == a {
			c.commands[i].State = "releasing"
		}
	}
	c.mu.Unlock()
	if receive(t, r.stopped) != a {
		t.Fatal("sibling stopped")
	}
	time.Sleep(50 * time.Millisecond)
	select {
	case <-c.released:
		t.Fatal("unconfirmed cleanup freed capacity")
	default:
	}
	r.mu.Lock()
	r.cleanupErr = false
	r.mu.Unlock()
	if receive(t, c.released) != a {
		t.Fatal("wrong allocation freed")
	}
	select {
	case <-r.stopped:
		t.Fatal("release stopped sibling")
	default:
	}
	c.mu.Lock()
	if c.delegated[a] != 1 || c.delegated[b] != 1 {
		t.Fatal("duplicate command started again", c.delegated)
	}
	c.mu.Unlock()
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	receive(t, r.stopped)
}
func TestManagerStartupConcurrencyCannotStarveLease(t *testing.T) {
	c, r, cfg := managerFixture(t, 3)
	r.ready = false
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg) }()
	receive(t, r.started)
	receive(t, r.started)
	time.Sleep(80 * time.Millisecond)
	select {
	case <-r.started:
		t.Fatal("startup concurrency exceeded")
	default:
	}
	c.mu.Lock()
	n := c.renewals
	c.mu.Unlock()
	if n < 3 {
		t.Fatal("slow starts starved host renewal")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
func TestManagerExpiredHostStopsWithoutFreeingCapacity(t *testing.T) {
	c, r, cfg := managerFixture(t, 1)
	done := make(chan error, 1)
	go func() { done <- Run(t.Context(), cfg) }()
	receive(t, r.started)
	c.mu.Lock()
	c.renewErr = errors.New("unreachable")
	c.mu.Unlock()
	receive(t, r.stopped)
	if err := <-done; err == nil {
		t.Fatal("lost host authority ignored")
	}
	select {
	case <-c.released:
		t.Fatal("lease loss falsely confirmed cleanup")
	default:
	}
}
func TestManagerRejectsChangedAssignmentBeforeDispatch(t *testing.T) {
	c, r, cfg := managerFixture(t, 1)
	c.commands[0].AppPort++
	if err := Run(t.Context(), cfg); err == nil {
		t.Fatal("tampered command accepted")
	}
	select {
	case <-r.started:
		t.Fatal("runtime touched before validation")
	default:
	}
}

func TestDelegationSupportsCPUOnGPUHostAndRefusesRevisionOrRouteSubstitution(t *testing.T) {
	c, _, _ := managerFixture(t, 1)
	d := c.plans[c.commands[0].Allocation]
	d.Plan.Inventory.GPUType = "H100"
	if _, err := appapi.ValidateHostDelegation(d, c.host); err != nil {
		t.Fatal("CPU allocation on GPU host refused", err)
	}
	for name, mutate := range map[string]func(*appapi.HostDelegation){"cross route": func(d *appapi.HostDelegation) { d.Credential.RouteHost = "10.0.0.9" }, "wrong revision": func(d *appapi.HostDelegation) { d.Plan.SpecSHA256 = strings.Repeat("f", 64) }, "wrong role": func(d *appapi.HostDelegation) { d.Credential.Token = "ht_" + strings.Repeat("c", 64) }, "host epoch": func(d *appapi.HostDelegation) { d.Plan.Assignment.HostEpoch++ }} {
		t.Run(name, func(t *testing.T) {
			bad := d
			mutate(&bad)
			if _, err := appapi.ValidateHostDelegation(bad, c.host); err == nil {
				t.Fatal("substituted delegation accepted")
			}
		})
	}
}

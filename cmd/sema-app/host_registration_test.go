package main

import (
	"encoding/json"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/provider/nebiusprov"
	"strings"
	"testing"
)

func reviewedPoolFixture() reviewedHostPoolConfig {
	p := nebiusprov.RetainedHostProfile{Machine: nebiusprov.Profile{Private: true, WorkerPath: "link", Project: "project-one", Region: "eu-north1", Subnet: "subnet-one", SecurityGroup: "group-one", Platform: "cpu-d3", Preset: "2vcpu-8gb", ImageID: "image-one", DiskGiB: 40, ControlURL: "https://api.example.test", AgentPath: "/opt/semaphore/sema-app", AgentSHA256: strings.Repeat("a", 64), AppPort: 18080, IngressPort: 18443}, NetworkID: "network-one", NetworkPolicySHA256: strings.Repeat("b", 64)}
	id, place := p.Identity()
	c := sharedWorkerConfig{ControlURL: p.Machine.ControlURL, Host: "host-one", Ref: "instance-one", Profile: id, Placement: place, AgentSHA256: p.Machine.AgentSHA256, HostEpoch: 1, Resources: appdir.HostResources{CPUMilli: 1000, MemoryBytes: 1 << 30, DiskBytes: 10 << 30}, ArtifactRoot: "/var/lib/semaphore/artifacts", StateFile: "/var/lib/semaphore/host/state.json", LaunchCredentialFile: "/var/lib/semaphore/host/launch-credential"}
	return reviewedHostPoolConfig{HostPoolConfig: appdir.HostPoolConfig{Pool: "reviewed", Provider: "nebius", PhysicalProfile: id, Placement: place, DefaultResources: appdir.HostResources{CPUMilli: 1000, MemoryBytes: 1 << 30, DiskBytes: 1 << 30}, PortStart: 24000, PortEnd: 24031}, RetainedHosts: []reviewedNebiusHost{{Profile: p, Worker: c, Organization: "org_one", Limits: appdir.HostLimits{Machines: 1}}}}
}
func TestReviewedHostPoolOfflineConfiguration(t *testing.T) {
	cfg := reviewedPoolFixture()
	if err := cfg.validate(); err != nil {
		t.Fatal(err)
	}
	spec, err := cfg.RetainedHosts[0].spec(cfg.HostPoolConfig)
	if err != nil || spec.LaunchConfigSHA256 != cfg.RetainedHosts[0].Worker.digest() || spec.ID != "host-one" || spec.Organization != "org_one" {
		t.Fatal(spec, err)
	}
	raw, _ := json.Marshal(cfg)
	var decoded reviewedHostPoolConfig
	if err := decodeProviderConfig(strings.NewReader(string(raw)), &decoded); err != nil || decoded.validate() != nil {
		t.Fatal("config roundtrip", err)
	}
	for _, tc := range []string{"duplicate", "wrong pool", "wrong org", "config drift", "limits drift"} {
		t.Run(tc, func(t *testing.T) {
			c := reviewedPoolFixture()
			switch tc {
			case "duplicate":
				c.RetainedHosts = append(c.RetainedHosts, c.RetainedHosts[0])
			case "wrong pool":
				c.PhysicalProfile = "nebius:" + strings.Repeat("f", 64)
			case "wrong org":
				c.RetainedHosts[0].Organization = ""
			case "config drift":
				c.RetainedHosts[0].Worker.AgentSHA256 = strings.Repeat("c", 64)
			case "limits drift":
				r := c.RetainedHosts[0]
				r.Worker.Host = "host-two"
				r.Worker.Ref = "instance-two"
				r.Limits.Machines = 2
				c.RetainedHosts = append(c.RetainedHosts, r)
			}
			if c.validate() == nil {
				t.Fatal("invalid reviewed registration accepted")
			}
		})
	}
}

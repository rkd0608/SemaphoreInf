package ec2prov

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/provider/scratch"
)

func gpuLaunchProfile() LaunchProfile {
	p := launchProfile()
	p.InstanceType = "g6.xlarge"
	p.GPU = appspec.GPU{Type: "L4", Count: 1}
	p.GPUProfilePath = "/etc/semaphore/gpu-profile.json"
	p.GPUProfileSHA256 = strings.Repeat("b", 64)
	return p
}

func gpuSpec(weights int64) appspec.Spec {
	spec := appspec.Spec{GPU: appspec.GPU{Type: "L4", Count: 1}}
	if weights > 0 {
		spec.Artifacts = &appspec.ArtifactManifest{Files: []appspec.ArtifactFile{{Size: weights}}}
	}
	return spec
}

func TestStoragePlanPerProfileAndRevision(t *testing.T) {
	withNVMe := gpuLaunchProfile()
	withNVMe.Scratch = scratch.Config{LocalNVMeGiB: 232} // g6.xlarge: 1 x 250 GB NVMe
	tuned := gpuLaunchProfile()
	tuned.RootVolume = RootVolume{ThroughputMiBps: 2000, IOPS: 80000}
	for name, tc := range map[string]struct {
		profile LaunchProfile
		spec    appspec.Spec
		want    StoragePlan
		local   bool
	}{
		"CPU worker: modest gp3 with throughput set": {launchProfile(), appspec.Spec{},
			StoragePlan{RootGiB: 45, ThroughputMiBps: 250, IOPS: 3000}, false},
		// (1 + 16*3 + 30) * 1.25 = 99 GiB, below the 200 GiB GPU floor.
		"GPU worker, small model, no instance store": {gpuLaunchProfile(), gpuSpec(1 << 30),
			StoragePlan{RootGiB: 200, ThroughputMiBps: 1000, IOPS: 16000}, false},
		// (128 + 48 + 30) * 1.25 = 257.5 -> 258 GiB.
		"GPU worker, largest bundle": {gpuLaunchProfile(), gpuSpec(appspec.MaxArtifactBytes),
			StoragePlan{RootGiB: 258, ThroughputMiBps: 1000, IOPS: 16000}, false},
		// A declared 10 GiB startup cache lives on the root volume with the weights, three
		// copies at most: (128 + 48 + 30 + 30) * 1.25 = 295 GiB.
		"GPU worker, largest bundle and a startup cache": {gpuLaunchProfile(), withStartupCache(gpuSpec(appspec.MaxArtifactBytes)),
			StoragePlan{RootGiB: 295, ThroughputMiBps: 1000, IOPS: 16000}, false},
		// With instance store the cache sits on it beside the weights, so the root is not grown.
		"instance store holds weights and cache": {withNVMe, withStartupCache(gpuSpec(1 << 30)),
			StoragePlan{RootGiB: 200, ThroughputMiBps: 1000, IOPS: 16000}, true},
		// Instance store holds the revision: weights go there; the root holds image layers.
		"instance store preferred": {withNVMe, gpuSpec(1 << 30),
			StoragePlan{RootGiB: 200, ThroughputMiBps: 1000, IOPS: 16000}, true},
		// Too much for 232 GiB of instance store: everything on a root sized for it.
		"instance store too small": {withNVMe, gpuSpec(appspec.MaxArtifactBytes),
			StoragePlan{RootGiB: 258, ThroughputMiBps: 1000, IOPS: 16000}, false},
		// 80,000 IOPS needs at least 160 GiB (500 IOPS per GiB); the 200 GiB floor covers it.
		"newest gp3 maximums": {tuned, gpuSpec(1 << 30),
			StoragePlan{RootGiB: 200, ThroughputMiBps: 2000, IOPS: 80000}, false},
	} {
		if err := tc.profile.Validate(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got, err := tc.profile.StoragePlan(tc.spec)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got.RootGiB != tc.want.RootGiB || got.ThroughputMiBps != tc.want.ThroughputMiBps || got.IOPS != tc.want.IOPS || got.LocalScratch() != tc.local || !got.Scratch.Fits {
			t.Errorf("%s: plan = %+v, want %+v local=%v", name, got, tc.want, tc.local)
		}
		// Every plan is a valid gp3 volume: size, IOPS per GiB and throughput per IOPS.
		if got.RootGiB < 1 || got.RootGiB > gp3MaxGiB || got.IOPS > gp3IOPSPerGiB*got.RootGiB || got.ThroughputMiBps*4 > got.IOPS {
			t.Errorf("%s: invalid gp3 volume %+v", name, got)
		}
	}
}

func TestStorageProfileValidation(t *testing.T) {
	for name, tc := range map[string]struct {
		mutate func(*LaunchProfile)
		ok     bool
	}{
		"defaults":                   {func(*LaunchProfile) {}, true},
		"ubuntu root device":         {func(p *LaunchProfile) { p.RootVolume.Device = "/dev/sda1" }, true},
		"initialization rate":        {func(p *LaunchProfile) { p.RootVolume.InitializationMiBps = 300 }, true},
		"raised floor":               {func(p *LaunchProfile) { p.Scratch = scratch.Config{MinGiB: 500, MaxGiB: 1000} }, true},
		"other device":               {func(p *LaunchProfile) { p.RootVolume.Device = "/dev/sdb" }, false},
		"throughput below baseline":  {func(p *LaunchProfile) { p.RootVolume.ThroughputMiBps = 100 }, false},
		"throughput above maximum":   {func(p *LaunchProfile) { p.RootVolume.ThroughputMiBps = 2001; p.RootVolume.IOPS = 80000 }, false},
		"iops above maximum":         {func(p *LaunchProfile) { p.RootVolume.IOPS = 80001 }, false},
		"throughput over iops ratio": {func(p *LaunchProfile) { p.RootVolume.ThroughputMiBps = 1000; p.RootVolume.IOPS = 3000 }, false},
		"initialization too fast":    {func(p *LaunchProfile) { p.RootVolume.InitializationMiBps = 400 }, false},
		"fill target on gp3":         {func(p *LaunchProfile) { p.Scratch.TargetFillSeconds = 60 }, false},
		"cap below default floor":    {func(p *LaunchProfile) { p.Scratch.MaxGiB = 20 }, false},
		"cap beyond gp3":             {func(p *LaunchProfile) { p.Scratch.MaxGiB = gp3MaxGiB + 1 }, false},
		"negative instance store":    {func(p *LaunchProfile) { p.Scratch.LocalNVMeGiB = -1 }, false},
	} {
		p := launchProfile()
		tc.mutate(&p)
		if err := p.Validate(); (err == nil) != tc.ok {
			t.Errorf("%s: valid=%v, err=%v", name, tc.ok, err)
		}
	}
	// A profile's storage keys decode from catalog JSON.
	var p LaunchProfile
	raw := `{"root_volume":{"device":"/dev/xvda","throughput_mibps":1000,"iops":16000},"scratch":{"local_nvme_gib":232}}`
	if err := json.Unmarshal([]byte(raw), &p); err != nil || p.RootVolume.IOPS != 16000 || p.Scratch.LocalNVMeGiB != 232 {
		t.Fatalf("decoded %+v: %v", p, err)
	}
	if out, _ := json.Marshal(launchProfile()); strings.Contains(string(out), "root_volume") || strings.Contains(string(out), "scratch") {
		t.Fatalf("a profile without storage settings must encode as before: %s", out)
	}
}

// A GPU worker gets a 1000 MiB/s, 16000 IOPS gp3 root; with instance store the boot script
// mounts it as the artifact root.
func TestGPULaunchSetsTheRootVolumeAndMountsInstanceStore(t *testing.T) {
	for _, nvme := range []int64{0, 232} {
		p := gpuLaunchProfile()
		p.Scratch.LocalNVMeGiB = nvme
		p.RootVolume.InitializationMiBps = 200
		l, err := NewLauncher(p, aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{AccessKeyID: launcherKey, SecretAccessKey: launcherSecret}, nil
		}))
		if err != nil {
			t.Fatal(err)
		}
		stub := &ec2Stub{reply: func(url.Values) (int, string, error) {
			return 200, "<RunInstancesResponse><instancesSet><item><instanceId>i-0123456789abcdef0</instanceId></item></instancesSet></RunInstancesResponse>", nil
		}}
		l.http.Transport = stub
		req := preparedRequest(t)
		var raw map[string]any
		if err := json.Unmarshal(req.Spec, &raw); err != nil {
			t.Fatal(err)
		}
		raw["gpu"] = map[string]any{"type": "L4", "count": 1}
		if req.Spec, err = json.Marshal(raw); err != nil {
			t.Fatal(err)
		}
		if _, err := l.CreatePreparedRevision(t.Context(), req); err != nil {
			t.Fatalf("nvme=%d: %v", nvme, err)
		}
		form := stub.requests[0]
		for key, want := range map[string]string{
			"BlockDeviceMapping.1.DeviceName": "/dev/xvda", "BlockDeviceMapping.1.Ebs.VolumeType": "gp3",
			"BlockDeviceMapping.1.Ebs.VolumeSize": "200", "BlockDeviceMapping.1.Ebs.Iops": "16000",
			"BlockDeviceMapping.1.Ebs.Throughput": "1000", "BlockDeviceMapping.1.Ebs.DeleteOnTermination": "true",
			"BlockDeviceMapping.1.Ebs.Encrypted": "true", "BlockDeviceMapping.1.Ebs.VolumeInitializationRate": "200",
		} {
			if got := form.Get(key); got != want {
				t.Fatalf("nvme=%d: %s = %q, want %q", nvme, key, got, want)
			}
		}
		script, err := base64.StdEncoding.DecodeString(form.Get("UserData"))
		if err != nil {
			t.Fatal(err)
		}
		mounts := strings.Contains(string(script), "mount -o noatime \"$1\" /var/lib/semaphore/artifacts")
		if mounts != (nvme > 0) || !strings.Contains(string(script), "install -d -m 0700 /var/lib/semaphore/artifacts") ||
			!strings.Contains(string(script), "--artifact-root /var/lib/semaphore/artifacts") {
			t.Fatalf("nvme=%d: instance store mount=%v in user data:\n%s", nvme, mounts, script)
		}
		if nvme > 0 && (!strings.Contains(string(script), "Instance Storage") || !strings.Contains(string(script), "mkfs.xfs -f -q")) {
			t.Fatalf("instance store setup is incomplete:\n%s", script)
		}
		path := filepath.Join(t.TempDir(), "user-data.sh")
		if err := os.WriteFile(path, script, 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("sh", "-n", path).CombinedOutput(); err != nil {
			t.Fatalf("nvme=%d: user data is not valid sh: %v %s", nvme, err, out)
		}
	}
}

// The example AWS GPU catalogs declare their instance store (g5.xlarge and g6.xlarge: one
// 250 GB NVMe SSD, 232 GiB) and decode strictly into a valid launch profile.
func TestCatalogGPUProfilesDeclareTheirScratchTier(t *testing.T) {
	for _, name := range []string{"aws-gpu-l4.json", "aws-gpu-a10g.json"} {
		raw, err := os.ReadFile(filepath.Join("../../../infra/provider-catalog", name))
		if err != nil {
			t.Fatal(err)
		}
		var catalog struct {
			Profiles []struct {
				Config json.RawMessage `json:"config"`
			} `json:"profiles"`
		}
		if err := json.Unmarshal(raw, &catalog); err != nil || len(catalog.Profiles) != 1 {
			t.Fatalf("%s: %v", name, err)
		}
		dec := json.NewDecoder(strings.NewReader(string(catalog.Profiles[0].Config)))
		dec.DisallowUnknownFields()
		var p LaunchProfile
		if err := dec.Decode(&p); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := p.Validate(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		plan, err := p.StoragePlan(gpuSpec(1 << 30))
		if err != nil || !plan.LocalScratch() || plan.ThroughputMiBps != 1000 || plan.IOPS != 16000 {
			t.Fatalf("%s: plan %+v, %v", name, plan, err)
		}
	}
}

func withStartupCache(spec appspec.Spec) appspec.Spec {
	spec.Startup = &appspec.Startup{Cache: &appspec.StartupCache{}}
	return spec
}

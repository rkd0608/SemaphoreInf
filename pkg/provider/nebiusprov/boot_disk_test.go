package nebiusprov

import (
	"encoding/json"
	"strings"
	"testing"

	compute "github.com/nebius/gosdk/proto/nebius/compute/v1"

	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/provider/scratch"
)

func TestBootDiskValidation(t *testing.T) {
	for name, tc := range map[string]struct {
		diskType string
		gib      int64
		ok       bool
	}{
		"default network ssd":        {"", 120, true},
		"explicit network ssd":       {DiskNetworkSSD, 120, true},
		"non-replicated, five units": {DiskNonReplicated, 465, true},
		"io m3, ten units":           {DiskIOM3, 930, true},
		"non-replicated off unit":    {DiskNonReplicated, 120, false},
		"io m3 off unit":             {DiskIOM3, 500, false},
		"unknown type":               {"network_hdd", 120, false},
		"quoted type":                {"network_ssd' x", 120, false},
		"too small":                  {"", 10, false},
		"too large":                  {DiskNonReplicated, 93 * 45, false},
	} {
		p := fakeProfile()
		p.DiskType, p.DiskGiB = tc.diskType, tc.gib
		if err := p.Validate(); (err == nil) != tc.ok {
			t.Errorf("%s: valid=%v, err=%v", name, tc.ok, err)
		}
	}
}

func TestBootDiskSpec(t *testing.T) {
	p := fakeProfile()
	spec := p.bootDiskSpec(p.DiskGiB)
	if spec.GetType() != compute.DiskSpec_NETWORK_SSD || spec.GetSizeGibibytes() != p.DiskGiB ||
		spec.GetSourceImageId() != p.ImageID || spec.GetDiskEncryption() != nil {
		t.Fatalf("default boot disk changed: %v", spec)
	}
	p.DiskType, p.DiskGiB = DiskNonReplicated, 465
	spec = p.bootDiskSpec(465)
	if spec.GetType() != compute.DiskSpec_NETWORK_SSD_NON_REPLICATED || spec.GetSizeGibibytes() != 465 ||
		spec.GetDiskEncryption().GetType() != compute.DiskEncryption_DISK_ENCRYPTION_MANAGED {
		t.Fatalf("non-replicated boot disk must be sized and encrypted: %v", spec)
	}
	p.DiskType = DiskIOM3
	if spec = p.bootDiskSpec(465); spec.GetType() != compute.DiskSpec_NETWORK_SSD_IO_M3 || spec.GetDiskEncryption() == nil {
		t.Fatalf("io m3 boot disk must be encrypted: %v", spec)
	}
}

// The launcher creates the VM with the profile's boot disk, not a fixed type.
func TestLauncherCreatesProfileBootDisk(t *testing.T) {
	f := newNebiusFake(t)
	profile := fakeProfile()
	profile.DiskType, profile.DiskGiB = DiskNonReplicated, 465
	svc := f.sdk.Services().Compute().V1()
	launcher, err := NewLauncher(profile, svc.Instance(), svc.Disk(), fakeLaunchKey)
	if err != nil {
		t.Fatal(err)
	}
	got, err := launcher.CreatePreparedRevision(t.Context(), preparedRequest(t))
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	disk := f.insts[got.Ref].GetSpec().GetBootDisk().GetManagedDisk().GetSpec()
	f.mu.Unlock()
	if disk.GetType() != compute.DiskSpec_NETWORK_SSD_NON_REPLICATED || disk.GetSizeGibibytes() != 465 ||
		disk.GetDiskEncryption().GetType() != compute.DiskEncryption_DISK_ENCRYPTION_MANAGED {
		t.Fatalf("created boot disk = %v", disk)
	}
}

func TestScratchConfigValidation(t *testing.T) {
	for name, tc := range map[string]struct {
		diskType string
		gib      int64
		config   scratch.Config
		ok       bool
	}{
		"no scratch on network ssd":       {"", 120, scratch.Config{}, true},
		"cap and fill on non-replicated":  {DiskNonReplicated, 465, scratch.Config{MaxGiB: 2325, TargetFillSeconds: 90}, true},
		"fill alone on io m3":             {DiskIOM3, 465, scratch.Config{TargetFillSeconds: 60}, true},
		"cap equal to the floor":          {DiskNonReplicated, 465, scratch.Config{MaxGiB: 465}, true},
		"scaling on network ssd":          {DiskNetworkSSD, 120, scratch.Config{TargetFillSeconds: 60}, false},
		"local nvme on nebius":            {DiskNonReplicated, 465, scratch.Config{LocalNVMeGiB: 1000}, false},
		"second floor":                    {DiskNonReplicated, 465, scratch.Config{MinGiB: 558}, false},
		"cap below disk_gib":              {DiskNonReplicated, 465, scratch.Config{MaxGiB: 372}, false},
		"cap off unit":                    {DiskNonReplicated, 465, scratch.Config{MaxGiB: 2000}, false},
		"cap above the boot disk maximum": {DiskNonReplicated, 465, scratch.Config{MaxGiB: 93 * 45}, false},
		"fill beyond the scratch maximum": {DiskNonReplicated, 465, scratch.Config{TargetFillSeconds: 4000}, false},
		"negative cap":                    {DiskNonReplicated, 465, scratch.Config{MaxGiB: -93}, false},
	} {
		p := fakeProfile()
		p.DiskType, p.DiskGiB, p.Scratch = tc.diskType, tc.gib, tc.config
		if err := p.Validate(); (err == nil) != tc.ok {
			t.Errorf("%s: valid=%v, err=%v", name, tc.ok, err)
		}
	}
}

func TestProfileScratchPlanKeepsTodaysDisksAndGrowsOnlyWhenNeeded(t *testing.T) {
	gpu := appspec.Spec{GPU: appspec.GPU{Type: "H100", Count: 1}}
	big := gpu
	big.Artifacts = &appspec.ArtifactManifest{Files: []appspec.ArtifactFile{{Size: appspec.MaxArtifactBytes}}}
	cached := big
	cached.Startup = &appspec.Startup{Cache: &appspec.StartupCache{}}
	for name, tc := range map[string]struct {
		diskType string
		gib      int64
		config   scratch.Config
		spec     appspec.Spec
		size     int64
		mibps    int64
		fits     bool
	}{
		// Production and stage today: 465 GiB non-replicated holds every valid revision.
		"production profile, small model": {DiskNonReplicated, 465, scratch.Config{}, gpu, 465, 410, true},
		"production profile, 128 GiB":     {DiskNonReplicated, 465, scratch.Config{}, big, 465, 410, true},
		// Without a scratch block or a startup block the disk never grows: disk_gib, byte for byte.
		"one unit floor, no opt-in": {DiskNonReplicated, 93, scratch.Config{}, big, 93, 82, false},
		// A startup block opts in: (128 + 48 + 10*3 + 30) * 1.25 = 295 GiB -> 4 units.
		"one unit floor, startup cache": {DiskNonReplicated, 93, scratch.Config{}, cached, 372, 328, true},
		// So does a scratch block: (128 + 48 + 30) * 1.25 = 257.5 -> 258 GiB -> 3 units.
		"one unit floor, scratch cap": {DiskNonReplicated, 93, scratch.Config{MaxGiB: 930}, big, 279, 246, true},
		// A fill target grows the disk for throughput: 144 GiB fetched in 120 s needs 1,229 MiB/s
		// write, 15 units.
		"fill target":             {DiskNonReplicated, 465, scratch.Config{TargetFillSeconds: 120}, big, 1395, 1230, true},
		"fill target under a cap": {DiskNonReplicated, 465, scratch.Config{TargetFillSeconds: 120, MaxGiB: 930}, big, 930, 820, true},
		// Network SSD never changes size; the plan reports that it does not fit.
		"network ssd stays put": {"", 120, scratch.Config{}, big, 120, 0, false},
	} {
		p := fakeProfile()
		p.DiskType, p.DiskGiB, p.Scratch = tc.diskType, tc.gib, tc.config
		if err := p.Validate(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		plan, err := p.ScratchPlan(tc.spec)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if plan.Kind != scratch.NetworkDisk || plan.SizeGiB != tc.size || plan.WriteMiBps != tc.mibps || plan.Fits != tc.fits {
			t.Errorf("%s: plan = %+v, want %d GiB, %d MiB/s write, fits=%v", name, plan, tc.size, tc.mibps, tc.fits)
		}
		if err := (Profile{DiskType: tc.diskType, DiskGiB: plan.SizeGiB}).validateBootDisk(); err != nil {
			t.Errorf("%s: planned disk %d GiB is not a valid boot disk: %v", name, plan.SizeGiB, err)
		}
	}
}

// The launcher creates the boot disk the scratch plan sizes from the revision's weights.
func TestLauncherSizesTheBootDiskFromTheRevision(t *testing.T) {
	f := newNebiusFake(t)
	profile := fakeProfile()
	profile.DiskType, profile.DiskGiB = DiskNonReplicated, 93
	svc := f.sdk.Services().Compute().V1()
	launcher, err := NewLauncher(profile, svc.Instance(), svc.Disk(), fakeLaunchKey)
	if err != nil {
		t.Fatal(err)
	}
	req := preparedRequest(t)
	var raw map[string]any
	if err := json.Unmarshal(req.Spec, &raw); err != nil {
		t.Fatal(err)
	}
	// 100 GiB of weights on a CPU revision: (100 + 2*3 + 30) * 1.25 = 170 GiB -> two units.
	raw["artifacts"] = map[string]any{"mount_path": appspec.ArtifactMountRoot, "files": []any{
		map[string]any{"path": "model.safetensors", "size": 100 << 30, "sha256": "sha256:" + strings.Repeat("d", 64)},
	}}
	if req.Spec, err = json.Marshal(raw); err != nil {
		t.Fatal(err)
	}
	req.ArtifactSHA256 = strings.Repeat("e", 64)
	got, err := launcher.CreatePreparedRevision(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	disk := f.insts[got.Ref].GetSpec().GetBootDisk().GetManagedDisk().GetSpec()
	f.mu.Unlock()
	if disk.GetSizeGibibytes() != 93 || disk.GetType() != compute.DiskSpec_NETWORK_SSD_NON_REPLICATED {
		t.Fatalf("without opt-in the boot disk = %v, want the profile's 93 GiB non-replicated", disk)
	}

	// With a scratch block the same revision gets the disk its bytes need.
	profile.Scratch = scratch.Config{MaxGiB: 930}
	if launcher, err = NewLauncher(profile, svc.Instance(), svc.Disk(), fakeLaunchKey); err != nil {
		t.Fatal(err)
	}
	req.AllocationID += "-scratch"
	if got, err = launcher.CreatePreparedRevision(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	disk = f.insts[got.Ref].GetSpec().GetBootDisk().GetManagedDisk().GetSpec()
	f.mu.Unlock()
	if disk.GetSizeGibibytes() != 186 || disk.GetType() != compute.DiskSpec_NETWORK_SSD_NON_REPLICATED {
		t.Fatalf("created boot disk = %v, want 186 GiB non-replicated", disk)
	}
}

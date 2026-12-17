package nebiusprov

import (
	"testing"

	compute "github.com/nebius/gosdk/proto/nebius/compute/v1"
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
	spec := p.bootDiskSpec()
	if spec.GetType() != compute.DiskSpec_NETWORK_SSD || spec.GetSizeGibibytes() != p.DiskGiB ||
		spec.GetSourceImageId() != p.ImageID || spec.GetDiskEncryption() != nil {
		t.Fatalf("default boot disk changed: %v", spec)
	}
	p.DiskType, p.DiskGiB = DiskNonReplicated, 465
	spec = p.bootDiskSpec()
	if spec.GetType() != compute.DiskSpec_NETWORK_SSD_NON_REPLICATED || spec.GetSizeGibibytes() != 465 ||
		spec.GetDiskEncryption().GetType() != compute.DiskEncryption_DISK_ENCRYPTION_MANAGED {
		t.Fatalf("non-replicated boot disk must be sized and encrypted: %v", spec)
	}
	p.DiskType = DiskIOM3
	if spec = p.bootDiskSpec(); spec.GetType() != compute.DiskSpec_NETWORK_SSD_IO_M3 || spec.GetDiskEncryption() == nil {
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

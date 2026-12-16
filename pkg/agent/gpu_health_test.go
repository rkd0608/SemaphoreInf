package agent

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

const (
	healthGPU0 = "GPU-00000000-1234-1234-1234-123456789abc"
	healthGPU1 = "GPU-00000001-1234-1234-1234-123456789abc"
	healthGPU2 = "GPU-00000002-1234-1234-1234-123456789abc"
)

// fakeHealthTools writes an nvidia-smi and a dmesg that print the named fixture files (shell
// builtins only) and returns their paths. Writing a file again changes the next reading.
func fakeHealthTools(t *testing.T) (dir, smi, dmesg string) {
	t.Helper()
	dir = t.TempDir()
	show := `show() { [ -f "$1" ] || return 0; while IFS= read -r line || [ -n "$line" ]; do printf '%s\n' "$line"; done < "$1"; }`
	smi = filepath.Join(dir, "nvidia-smi")
	script := "#!/bin/sh\n" + show + `
if [ "$1" = nvlink ]; then show ` + dir + `/nvlink; [ -f ` + dir + `/nvlinkfail ] && exit 3; exit 0; fi
case "$3" in --id=*) id=${3#--id=}; [ -f ` + dir + `/query ] || exit 6; while IFS= read -r line || [ -n "$line" ]; do case "$line" in "$id"*) printf '%s\n' "$line";; esac; done < ` + dir + `/query; exit 0;; esac
if [ -f ` + dir + `/bulkfail ]; then printf '%s\n' 'Unable to determine the device handle for GPU0000:2A:00.0: Unknown Error'; exit 255; fi
show ` + dir + `/query
[ -f ` + dir + `/fail ] && exit 15
exit 0
`
	if err := os.WriteFile(smi, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	dmesg = filepath.Join(dir, "dmesg")
	if err := os.WriteFile(dmesg, []byte("#!/bin/sh\n"+show+"\nshow "+dir+"/kmsg\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir, smi, dmesg
}

func writeFixture(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

const healthyQuery = healthGPU0 + ", 00000000:18:00.0, 0, [N/A], No, No\n" +
	healthGPU1 + ", 00000000:2A:00.0, 0, [N/A], No, No\n" +
	healthGPU2 + ", 00000000:3A:00.0, [N/A], [N/A], [N/A], [N/A]\n"

func TestDeviceHealthReportsEachFaultByUUID(t *testing.T) {
	dir, smi, dmesg := fakeHealthTools(t)
	probe := &DeviceHealthProbe{NvidiaSMI: smi, Dmesg: dmesg, Devices: []string{healthGPU0, healthGPU1, healthGPU2}}
	writeFixture(t, dir, "query", healthyQuery)
	writeFixture(t, dir, "kmsg", "[  10.1] NVRM: Xid (PCI:0000:18:00): 79, pid=1, GPU has fallen off the bus.\n")
	// The first reading primes the kernel log: an Xid from before the agent started is not new.
	if faults, err := probe.Check(t.Context()); err != nil || len(faults) != 0 {
		t.Fatal("healthy host", faults, err)
	}
	cases := []struct {
		name, query, kmsg string
		want              []DeviceFault
	}{
		{"uncorrectable ECC", healthGPU0 + ", 00000000:18:00.0, 2, [N/A], No, No\n" + healthGPU1 + ", 00000000:2A:00.0, 0, [N/A], No, No\n" + healthGPU2 + ", 00000000:3A:00.0, 0, No, No, No\n", "",
			[]DeviceFault{{healthGPU0, "ecc_uncorrected"}}},
		{"row remap failure and pending", healthGPU0 + ", 00000000:18:00.0, 0, [N/A], Yes, Yes\n" + healthGPU1 + ", 00000000:2A:00.0, 0, [N/A], Yes, No\n" + healthGPU2 + ", 00000000:3A:00.0, 0, Yes, No, No\n", "",
			[]DeviceFault{{healthGPU0, "row_remap_failure"}, {healthGPU1, "row_remap_pending"}, {healthGPU2, "retired_pages_pending"}}},
		{"a GPU fell off the bus", healthGPU0 + ", 00000000:18:00.0, 0, [N/A], No, No\n" + healthGPU2 + ", 00000000:3A:00.0, 0, No, No, No\n", "",
			[]DeviceFault{{healthGPU1, "lost"}}},
		{"a new fatal Xid on a known bus", healthyQuery,
			"[  10.1] NVRM: Xid (PCI:0000:18:00): 79, pid=1, GPU has fallen off the bus.\n[  99.0] NVRM: Xid (PCI:0000:2a:00): 48, pid=9, An uncorrectable double bit error\n[  99.1] NVRM: Xid (PCI:0000:3a:00): 13, pid=9, Graphics Exception\n",
			[]DeviceFault{{healthGPU1, "xid_48"}}},
	}
	for _, c := range cases {
		writeFixture(t, dir, "query", c.query)
		if c.kmsg != "" {
			writeFixture(t, dir, "kmsg", c.kmsg)
		}
		faults, err := probe.Check(t.Context())
		if err != nil || !slices.Equal(faults, c.want) {
			t.Fatalf("%s: got %v %v, want %v", c.name, faults, err, c.want)
		}
	}
	// An Xid already reported is not reported again; an application Xid (13) never is.
	writeFixture(t, dir, "query", healthyQuery)
	if faults, err := probe.Check(t.Context()); err != nil || len(faults) != 0 {
		t.Fatal("an old Xid was reported again", faults, err)
	}
}

func TestDeviceHealthReadsPartialOutputWhenAGPUIsLost(t *testing.T) {
	dir, smi, _ := fakeHealthTools(t)
	probe := &DeviceHealthProbe{NvidiaSMI: smi, Devices: []string{healthGPU0, healthGPU1}}
	writeFixture(t, dir, "query", healthGPU0+", 00000000:18:00.0, 0, [N/A], No, No\nUnable to determine the device handle for GPU0000:2A:00.0: GPU is lost.  Reboot the system to recover this GPU\n")
	writeFixture(t, dir, "fail", "")
	faults, err := probe.Check(t.Context())
	if err != nil || !slices.Equal(faults, []DeviceFault{{healthGPU1, "lost"}}) {
		t.Fatal(faults, err)
	}
	// Nothing readable is a collector outage, not evidence about any GPU.
	writeFixture(t, dir, "query", "NVIDIA-SMI has failed because it couldn't communicate with the NVIDIA driver.\n")
	if faults, err := probe.Check(t.Context()); err == nil || len(faults) != 0 {
		t.Fatal("an unreadable tool was taken as GPU evidence", faults, err)
	}
	// A reading this probe does not understand is an error, never silently healthy.
	writeFixture(t, dir, "query", healthGPU0+", 00000000:18:00.0, maybe, [N/A], No, No\n"+healthGPU1+", 00000000:2A:00.0, 0, [N/A], No, No\n")
	if _, err := probe.Check(t.Context()); err == nil {
		t.Fatal("an unknown ECC value was accepted")
	}
}

func TestDeviceHealthFindsADownedNVLink(t *testing.T) {
	dir, smi, _ := fakeHealthTools(t)
	probe := &DeviceHealthProbe{NvidiaSMI: smi, Devices: []string{healthGPU0, healthGPU1}, NVLink: true}
	writeFixture(t, dir, "query", healthGPU0+", 00000000:18:00.0, 0, [N/A], No, No\n"+healthGPU1+", 00000000:2A:00.0, 0, [N/A], No, No\n")
	links := "GPU 0: NVIDIA H100 80GB HBM3 (UUID: " + healthGPU0 + ")\n\t Link 0: 26.562 GB/s\n\t Link 1: 26.562 GB/s\nGPU 1: NVIDIA H100 80GB HBM3 (UUID: " + healthGPU1 + ")\n\t Link 0: 26.562 GB/s\n\t Link 1: <inactive>\n"
	writeFixture(t, dir, "nvlink", links)
	faults, err := probe.Check(t.Context())
	if err != nil || !slices.Equal(faults, []DeviceFault{{healthGPU1, "nvlink_down"}}) {
		t.Fatal(faults, err)
	}
	// A GPU whose links are not listed at all has lost NVLink too.
	writeFixture(t, dir, "nvlink", "GPU 0: NVIDIA H100 80GB HBM3 (UUID: "+healthGPU0+")\n\t Link 0: 26.562 GB/s\n")
	if faults, err := probe.Check(t.Context()); err != nil || !slices.Equal(faults, []DeviceFault{{healthGPU1, "nvlink_down"}}) {
		t.Fatal(faults, err)
	}
}

// Review fix: a lost GPU can make the bulk query print nothing for any GPU. Each GPU is then
// read on its own; one that still cannot be read while another can is lost. The kernel log is
// read even when the query fails.
func TestDeviceHealthFindsALostGPUWhenTheBulkQueryFails(t *testing.T) {
	dir, smi, dmesg := fakeHealthTools(t)
	probe := &DeviceHealthProbe{NvidiaSMI: smi, Dmesg: dmesg, Devices: []string{healthGPU0, healthGPU1}}
	writeFixture(t, dir, "query", healthGPU0+", 00000000:18:00.0, 0, [N/A], No, No\n"+healthGPU1+", 00000000:2A:00.0, 0, [N/A], No, No\n")
	if faults, err := probe.Check(t.Context()); err != nil || len(faults) != 0 {
		t.Fatal(faults, err)
	}
	writeFixture(t, dir, "bulkfail", "")
	writeFixture(t, dir, "query", healthGPU0+", 00000000:18:00.0, 0, [N/A], No, No\n")
	writeFixture(t, dir, "kmsg", "[  50.0] NVRM: Xid (PCI:0000:2a:00): 79, pid=1, GPU has fallen off the bus.\n")
	faults, err := probe.Check(t.Context())
	if err != nil || !slices.Equal(faults, []DeviceFault{{healthGPU1, "lost"}}) {
		t.Fatal(faults, err)
	}
	// No GPU readable at all is an outage; the kernel log is still read.
	if err := os.Remove(filepath.Join(dir, "query")); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, dir, "kmsg", "[  50.0] NVRM: Xid (PCI:0000:2a:00): 79, pid=1, GPU has fallen off the bus.\n[  60.0] NVRM: Xid (PCI:0000:18:00): 48, pid=1, DBE\n")
	faults, err = probe.Check(t.Context())
	if err == nil || !slices.Equal(faults, []DeviceFault{{healthGPU0, "xid_48"}}) {
		t.Fatal("outage", faults, err)
	}
}

// Review fix: a failed or empty NVLink status blames no GPU.
func TestDeviceHealthTreatsAnUnreadableNVLinkStatusAsAnOutage(t *testing.T) {
	dir, smi, _ := fakeHealthTools(t)
	probe := &DeviceHealthProbe{NvidiaSMI: smi, Devices: []string{healthGPU0, healthGPU1}, NVLink: true}
	writeFixture(t, dir, "query", healthGPU0+", 00000000:18:00.0, 0, [N/A], No, No\n"+healthGPU1+", 00000000:2A:00.0, 0, [N/A], No, No\n")
	writeFixture(t, dir, "nvlink", "")
	if faults, err := probe.Check(t.Context()); err == nil || len(faults) != 0 {
		t.Fatal("empty status", faults, err)
	}
	writeFixture(t, dir, "nvlink", "GPU 0: NVIDIA H100 80GB HBM3 (UUID: "+healthGPU0+")\n\t Link 0: <inactive>\n")
	writeFixture(t, dir, "nvlinkfail", "")
	if faults, err := probe.Check(t.Context()); err == nil || len(faults) != 0 {
		t.Fatal("failed status", faults, err)
	}
}

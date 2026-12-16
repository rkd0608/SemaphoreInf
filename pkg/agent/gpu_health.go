package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Device health (Plan 38 M4). A GPU that faults must fail its whole replica and stay out of
// placement. Each signal below is a hard fault by NVIDIA's guidance, so one reading is enough;
// there is no hysteresis. Gray signals (correctable ECC bursts, low utilization) stay with the
// watchdog. Every reading is keyed by UUID; nvidia-smi indexes are never trusted across calls.
//
// Signals, by reason code:
//   - lost: an enrolled GPU is missing from nvidia-smi (fallen off the bus, GPU is lost);
//   - row_remap_failure, row_remap_pending, retired_pages_pending: memory needs a reset;
//   - ecc_uncorrected: volatile uncorrectable ECC errors since the driver loaded;
//   - xid_<n>: a fatal Xid in the kernel log, mapped by PCI bus to the UUID;
//   - nvlink_down: on an NVSwitch host, a GPU with an inactive or missing NVLink.
//
// The kernel log is primed on the first check: an Xid logged before the agent started is not
// reported. Persistent faults (lost, ECC, row remaps) are read again on every check, so a
// restarted agent finds them; an Xid alone is seen only once.

// DeviceFault is one faulted GPU and its reason code.
type DeviceFault struct {
	UUID   string
	Reason string
}

// fatalXids need a GPU reset or are hardware faults: 48 double-bit ECC, 64 row-remap failure,
// 74 NVLink error, 79 fallen off the bus, 95 uncontained ECC, 119/120 GSP errors. Application
// faults (13, 31, 43) are not device faults, and neither is 94 (contained ECC: the application
// restarts; a pending row remap is read separately).
var fatalXids = map[int]bool{48: true, 64: true, 74: true, 79: true, 95: true, 119: true, 120: true}

// faultRank orders reasons when one GPU shows several; the most severe is reported.
var faultRank = []string{"lost", "row_remap_failure", "ecc_uncorrected", "xid", "nvlink_down", "row_remap_pending", "retired_pages_pending"}

const healthQuery = "uuid,pci.bus_id,ecc.errors.uncorrected.volatile.total,retired_pages.pending,remapped_rows.pending,remapped_rows.failure"

var (
	xidLine      = regexp.MustCompile(`NVRM: Xid \(PCI:([0-9a-fA-F]+):([0-9a-fA-F]{2}):([0-9a-fA-F]{2})\): (\d+),`)
	nvlinkGPU    = regexp.MustCompile(`^GPU \d+: .*\(UUID: (GPU-[0-9a-fA-F-]+)\)\s*$`)
	nvlinkStatus = regexp.MustCompile(`^\s*Link \d+: (.+)$`)
)

// DeviceHealthProbe reads the health of a host's enrolled GPUs. It is safe for concurrent use.
type DeviceHealthProbe struct {
	NvidiaSMI string   // path to nvidia-smi
	Dmesg     string   // path to dmesg; empty skips Xid scanning
	Devices   []string // enrolled GPU UUIDs
	NVLink    bool     // the host is NVSwitch: every NVLink must be up

	mu     sync.Mutex
	bus    map[string]string // normalized PCI bus → UUID, learned from readings
	seen   map[string]bool   // kernel log lines already judged
	primed bool
}

// Check reads every signal once and returns the faulted GPUs, one per UUID, sorted by UUID. An
// error means some evidence could not be read; faults found elsewhere are still returned.
func (p *DeviceHealthProbe) Check(ctx context.Context) ([]DeviceFault, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.bus == nil {
		p.bus, p.seen = map[string]string{}, map[string]bool{}
	}
	found := map[string]string{}
	add := func(uuid, reason string) {
		if !slices.Contains(p.Devices, uuid) {
			return
		}
		if old, ok := found[uuid]; !ok || rankOf(reason) < rankOf(old) {
			found[uuid] = reason
		}
	}
	var errs []error
	read, err := p.readDevices(ctx, add)
	if err != nil {
		errs = append(errs, err)
	}
	if p.Dmesg != "" {
		if err := p.readKernelLog(ctx, add); err != nil {
			errs = append(errs, err)
		}
	}
	if p.NVLink && len(read) > 0 {
		if err := p.readNVLink(ctx, read, add); err != nil {
			errs = append(errs, err)
		}
	}
	faults := make([]DeviceFault, 0, len(found))
	for uuid, reason := range found {
		faults = append(faults, DeviceFault{uuid, reason})
	}
	slices.SortFunc(faults, func(a, b DeviceFault) int { return strings.Compare(a.UUID, b.UUID) })
	return faults, errors.Join(errs...)
}

func rankOf(reason string) int {
	if strings.HasPrefix(reason, "xid_") {
		reason = "xid"
	}
	return slices.Index(faultRank, reason)
}

// runTool runs a tool and returns its stdout and whether it exited zero. nvidia-smi may exit
// non-zero when one GPU is lost and still print the others, so stdout is kept on an exit
// error; a missing tool, a timeout or oversized output is an error.
func runTool(ctx context.Context, path string, args ...string) ([]byte, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, args...).Output()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
			return nil, false, fmt.Errorf("%w: %v", ErrNoGPUTool, err)
		}
		return nil, false, fmt.Errorf("gpu health: %s failed: %w", path, err)
	}
	if ctx.Err() != nil {
		return nil, false, fmt.Errorf("gpu health: %s timed out", path)
	}
	if len(out) > 1<<20 {
		return nil, false, fmt.Errorf("gpu health: %s output too large", path)
	}
	return out, err == nil, nil
}

// readDevices reads every enrolled GPU. When the bulk query leaves some out (a lost GPU can
// make nvidia-smi print nothing for any device), each missing GPU is queried on its own: one
// that still cannot be read while another can is lost. When no GPU can be read at all, the
// tool or driver is down, which is an outage and not evidence about any one GPU.
func (p *DeviceHealthProbe) readDevices(ctx context.Context, add func(string, string)) (map[string]bool, error) {
	out, _, err := runTool(ctx, p.NvidiaSMI, "--query-gpu="+healthQuery, "--format=csv,noheader,nounits")
	if err != nil {
		return nil, err
	}
	read, err := p.readQuery(out, add, map[string]bool{})
	if err != nil {
		return nil, err
	}
	var missing []string
	for _, d := range p.Devices {
		if !read[d] {
			missing = append(missing, d)
		}
	}
	if len(missing) == 0 {
		return read, nil
	}
	for _, d := range missing {
		out, _, err := runTool(ctx, p.NvidiaSMI, "--query-gpu="+healthQuery, "--format=csv,noheader,nounits", "--id="+d)
		if err != nil {
			return read, err
		}
		if read, err = p.readQuery(out, add, read); err != nil {
			return read, err
		}
	}
	if len(read) == 0 {
		return nil, errors.New("gpu health: nvidia-smi reported no device")
	}
	for _, d := range p.Devices {
		if !read[d] {
			add(d, "lost")
		}
	}
	return read, nil
}

// readQuery reads one line per GPU. Lines that are not a GPU reading (nvidia-smi's own error
// text for a lost GPU) are skipped; a reading with a value this probe does not understand is an
// error, never taken as healthy. Nothing readable is an error: a collector outage is not
// evidence about any GPU.
func (p *DeviceHealthProbe) readQuery(out []byte, add func(string, string), read map[string]bool) (map[string]bool, error) {
	for _, raw := range bytes.Split(out, []byte("\n")) {
		line := strings.TrimSpace(string(raw))
		if !strings.HasPrefix(line, "GPU-") {
			continue
		}
		f := strings.Split(line, ",")
		if len(f) != 6 {
			return nil, fmt.Errorf("gpu health: %d fields, want 6", len(f))
		}
		for i := range f {
			f[i] = strings.TrimSpace(f[i])
		}
		uuid := f[0]
		bus, ok := normalizeBus(f[1])
		if !ok || read[uuid] {
			return nil, fmt.Errorf("gpu health: bad or repeated reading for %s", uuid)
		}
		p.bus[bus] = uuid
		read[uuid] = true
		ecc, err := countValue(f[2])
		if err != nil {
			return nil, err
		}
		if ecc > 0 {
			add(uuid, "ecc_uncorrected")
		}
		for i, reason := range []string{"retired_pages_pending", "row_remap_pending", "row_remap_failure"} {
			yes, err := flagValue(f[3+i])
			if err != nil {
				return nil, err
			}
			if yes {
				add(uuid, reason)
			}
		}
	}
	return read, nil
}

func unsupported(v string) bool {
	return v == "[N/A]" || v == "N/A" || v == "[Not Supported]" || v == "Not Supported"
}

func countValue(v string) (int64, error) {
	if unsupported(v) {
		return 0, nil
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("gpu health: count %q", v)
	}
	return n, nil
}

func flagValue(v string) (bool, error) {
	switch {
	case unsupported(v), v == "No", v == "0":
		return false, nil
	case v == "Yes":
		return true, nil
	}
	if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
		return true, nil
	}
	return false, fmt.Errorf("gpu health: flag %q", v)
}

// normalizeBus turns nvidia-smi's 00000000:18:00.0 and the kernel's 0000:18:00 into 0000:18:00.
func normalizeBus(v string) (string, bool) {
	v = strings.TrimSuffix(strings.ToLower(v), ".0")
	parts := strings.Split(v, ":")
	if len(parts) != 3 || len(parts[1]) != 2 || len(parts[2]) != 2 {
		return "", false
	}
	domain, err := strconv.ParseUint(parts[0], 16, 32)
	if err != nil {
		return "", false
	}
	return fmt.Sprintf("%04x:%s:%s", domain, parts[1], parts[2]), true
}

// readKernelLog reports fatal Xids logged since the previous check.
func (p *DeviceHealthProbe) readKernelLog(ctx context.Context, add func(string, string)) error {
	out, ok, err := runTool(ctx, p.Dmesg)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("gpu health: dmesg failed")
	}
	primed := p.primed
	p.primed = true
	for _, raw := range bytes.Split(out, []byte("\n")) {
		line := string(raw)
		m := xidLine.FindStringSubmatch(line)
		if m == nil || p.seen[line] {
			continue
		}
		p.seen[line] = true
		if !primed {
			continue
		}
		xid, err := strconv.Atoi(m[4])
		if err != nil || !fatalXids[xid] {
			continue
		}
		bus, ok := normalizeBus(m[1] + ":" + m[2] + ":" + m[3])
		if uuid, known := p.bus[bus]; ok && known {
			add(uuid, "xid_"+m[4])
		}
	}
	if len(p.seen) > 100000 {
		return errors.New("gpu health: kernel log memory bound reached")
	}
	return nil
}

// readNVLink reports every read GPU that has an inactive NVLink or no NVLink listed at all.
// Only a clean reading counts: a failed or empty status is an error and blames no GPU.
func (p *DeviceHealthProbe) readNVLink(ctx context.Context, read map[string]bool, add func(string, string)) error {
	out, ok, err := runTool(ctx, p.NvidiaSMI, "nvlink", "--status")
	if err != nil {
		return err
	}
	if !ok || !nvlinkGPU.Match(firstNVLinkHeader(out)) {
		return errors.New("gpu health: nvlink status unreadable")
	}
	links := map[string]int{}
	current := ""
	for _, raw := range bytes.Split(out, []byte("\n")) {
		line := string(raw)
		if m := nvlinkGPU.FindStringSubmatch(line); m != nil {
			current = m[1]
			continue
		}
		m := nvlinkStatus.FindStringSubmatch(line)
		if m == nil || current == "" {
			continue
		}
		if strings.Contains(m[1], "inactive") {
			add(current, "nvlink_down")
		}
		links[current]++
	}
	for uuid := range read {
		if links[uuid] == 0 {
			add(uuid, "nvlink_down")
		}
	}
	return nil
}

func firstNVLinkHeader(out []byte) []byte {
	for _, line := range bytes.Split(out, []byte("\n")) {
		if nvlinkGPU.Match(line) {
			return line
		}
	}
	return nil
}

package snapshot

import (
	"context"
	"fmt"
)

// The fleet's nvproxy driver policy (ADR-148 pin kept, user 2026-12-18: "Keep .13").
//
// The R595 fleet runs host driver 595.112.13, the build that fixes CVE-2026-65152 (NVIDIA
// bulletin 5950, 2026-12-07); 595.112.07 is affected and was rejected as the pin. gVisor's
// nvproxy (release-20261214.0 and master on 2026-12-18) registers only 595.112.07 in the 595
// branch, so runsc runs with --nvproxy-driver-version=595.112.07 on a 595.112.13 host: the
// open-gpu-kernel-modules diff 595.112.07...595.112.13 is one commit that touches no file
// under src/common/sdk/nvidia/inc and no UVM ioctl header, the same evidence gVisor uses to
// register a build on an older ABI. Any other host driver is refused unless the operator
// overrides the policy explicitly.
const (
	// PinnedHostDriver is the fleet R595 driver (ADR-148).
	PinnedHostDriver = "595.112.13"
	// PinnedNvproxyABI is the nvproxy ABI runsc runs with on PinnedHostDriver.
	PinnedNvproxyABI = "595.112.07"
	// ReasonNvproxyDriver: the host driver is outside the approved nvproxy list.
	ReasonNvproxyDriver = "nvproxy_driver_unapproved"
)

// approvedNvproxyDrivers maps an approved host driver to the ABI forced on it; "" means
// nvproxy supports the driver natively and no flag is passed.
var approvedNvproxyDrivers = map[string]string{
	PinnedHostDriver: PinnedNvproxyABI,
	PinnedNvproxyABI: "",
}

// NvproxyPolicy decides runsc's --nvproxy-driver-version from the host driver.
type NvproxyPolicy struct {
	// Override admits a host driver outside the approved list. It is an operator decision,
	// recorded in the snapshot manifest, never a fallback.
	Override bool
	// OverrideABI is the ABI forced on an overridden driver; empty runs it natively, which
	// nvproxy refuses unless it lists the driver.
	OverrideABI string
}

// NvproxyChoice is the policy's answer for one host driver.
type NvproxyChoice struct {
	HostDriver string
	// Flag is the --nvproxy-driver-version value; empty passes no flag.
	Flag string
	// ABI is the driver ABI nvproxy runs with: Flag, or the host driver.
	ABI string
	// Forced is true when Flag is set; Overridden when the driver is outside the policy.
	Forced, Overridden bool
}

// Resolve returns the choice for a host driver. A driver outside the approved list is a
// *FallbackError with ReasonNvproxyDriver unless Override is set.
func (p NvproxyPolicy) Resolve(hostDriver string) (NvproxyChoice, error) {
	if !driverABIRE.MatchString(hostDriver) || hostDriver == "latest" {
		return NvproxyChoice{}, &FallbackError{Reason: ReasonNvproxyDriver, Err: fmt.Errorf("host driver %q is not x.y.z", hostDriver)}
	}
	if p.OverrideABI != "" && (!p.Override || !driverABIRE.MatchString(p.OverrideABI)) {
		return NvproxyChoice{}, fmt.Errorf("snapshot: nvproxy override ABI %q needs the override and must be x.y.z or latest", p.OverrideABI)
	}
	if flag, ok := approvedNvproxyDrivers[hostDriver]; ok && p.OverrideABI == "" {
		// An approved driver keeps its mapping even under the override (595.112.13 must not
		// run natively, which nvproxy refuses); the override is still recorded.
		return choice(hostDriver, flag, p.Override), nil
	}
	if !p.Override {
		return NvproxyChoice{}, &FallbackError{Reason: ReasonNvproxyDriver, Err: fmt.Errorf(
			"host driver %s is not approved for nvproxy (approved: %s forced to ABI %s, %s native); an operator override is required",
			hostDriver, PinnedHostDriver, PinnedNvproxyABI, PinnedNvproxyABI)}
	}
	return choice(hostDriver, p.OverrideABI, true), nil
}

func choice(driver, flag string, overridden bool) NvproxyChoice {
	c := NvproxyChoice{HostDriver: driver, Flag: flag, ABI: driver, Forced: flag != "", Overridden: overridden}
	if flag != "" {
		c.ABI = flag
	}
	return c
}

// HostDriver reads the host's NVIDIA driver version through nvidia-smi.
func HostDriver(ctx context.Context, r Runner, nvidiaSMI string) (string, error) {
	out, err := r.Run(ctx, orDefault(nvidiaSMI, "nvidia-smi"), "--query-gpu=name,compute_cap,uuid,driver_version", "--format=csv,noheader")
	if err != nil {
		return "", fmt.Errorf("snapshot: read host driver: %w", err)
	}
	_, driver, err := ParseGPUFacts(out)
	return driver, err
}

// Configure reads the host driver, applies the runsc's Policy and sets NvproxyDriverVersion
// to the chosen flag. Call it once before the first runsc command.
func (r *Runsc) Configure(ctx context.Context, nvidiaSMI string) (NvproxyChoice, error) {
	driver, err := HostDriver(ctx, r.Runner, nvidiaSMI)
	if err != nil {
		return NvproxyChoice{}, err
	}
	c, err := r.Policy.Resolve(driver)
	if err != nil {
		return NvproxyChoice{}, err
	}
	r.NvproxyDriverVersion = c.Flag
	return c, nil
}

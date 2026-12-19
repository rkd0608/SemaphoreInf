package snapshot

import (
	"context"
	"errors"
	"testing"
)

func TestNvproxyPolicyResolve(t *testing.T) {
	cases := []struct {
		name   string
		p      NvproxyPolicy
		driver string
		want   NvproxyChoice
	}{
		{"fleet pin forces the 07 ABI", NvproxyPolicy{}, "595.112.13",
			NvproxyChoice{HostDriver: "595.112.13", Flag: "595.112.07", ABI: "595.112.07", Forced: true}},
		{"07 runs natively", NvproxyPolicy{}, "595.112.07",
			NvproxyChoice{HostDriver: "595.112.07", ABI: "595.112.07"}},
		{"override native", NvproxyPolicy{Override: true}, "580.196.11",
			NvproxyChoice{HostDriver: "580.196.11", ABI: "580.196.11", Overridden: true}},
		{"override forced", NvproxyPolicy{Override: true, OverrideABI: "580.196.11"}, "580.196.13",
			NvproxyChoice{HostDriver: "580.196.13", Flag: "580.196.11", ABI: "580.196.11", Forced: true, Overridden: true}},
		{"override on the pin is recorded", NvproxyPolicy{Override: true, OverrideABI: "595.112.07"}, "595.112.13",
			NvproxyChoice{HostDriver: "595.112.13", Flag: "595.112.07", ABI: "595.112.07", Forced: true, Overridden: true}},
	}
	for _, c := range cases {
		got, err := c.p.Resolve(c.driver)
		if err != nil || got != c.want {
			t.Errorf("%s: %+v %v", c.name, got, err)
		}
	}
	for _, d := range []string{"580.196.11", "595.104.02", "latest", "595.112", ""} {
		_, err := NvproxyPolicy{}.Resolve(d)
		var fb *FallbackError
		if !errors.As(err, &fb) || fb.Reason != ReasonNvproxyDriver {
			t.Errorf("%q: %v", d, err)
		}
	}
	if _, err := (NvproxyPolicy{OverrideABI: "595.112.07"}).Resolve("595.112.13"); err == nil {
		t.Error("override ABI without the override accepted")
	}
	if _, err := (NvproxyPolicy{Override: true, OverrideABI: "x"}).Resolve("595.112.13"); err == nil {
		t.Error("bad override ABI accepted")
	}
}

func TestRunscConfigureAndFactsGuard(t *testing.T) {
	ctx := context.Background()
	f := newFakeRunner()
	f.outputs["nvidia-smi --query-gpu=name,compute_cap,uuid,driver_version"] = "NVIDIA H100 80GB HBM3, 9.0, GPU-1, 595.112.13\n"
	f.outputs["nvidia-smi"] = "| NVIDIA-SMI 595.112.13   Driver Version: 595.112.13   CUDA Version: 13.2 |"
	f.outputs["runsc --version"] = "runsc version release-20261214.0\n"
	rs := &Runsc{Root: "/run/r", Runner: f}
	c, err := rs.Configure(ctx, "")
	if err != nil || c.Flag != "595.112.07" || rs.NvproxyDriverVersion != "595.112.07" {
		t.Fatalf("configure: %+v %v %q", c, err, rs.NvproxyDriverVersion)
	}
	facts, err := FactsReader{Runner: f, Runsc: rs}.Read(ctx, []string{"GPU-1"})
	if err != nil || facts.NvproxyABI != "595.112.07" || !facts.NvproxyForced || facts.NvproxyOverride {
		t.Fatalf("facts: %+v %v", facts, err)
	}
	// A runsc started without the policy's flag is caught when facts are read.
	stale := &Runsc{Root: "/run/r", Runner: f}
	_, err = FactsReader{Runner: f, Runsc: stale}.Read(ctx, []string{"GPU-1"})
	var fb *FallbackError
	if !errors.As(err, &fb) || fb.Reason != ReasonNvproxyDriver {
		t.Errorf("stale flag: %v", err)
	}
	// An unapproved host driver is refused at configure time.
	f.outputs["nvidia-smi --query-gpu=name,compute_cap,uuid,driver_version"] = "NVIDIA H100 80GB HBM3, 9.0, GPU-1, 580.196.11\n"
	if _, err := (&Runsc{Root: "/run/r", Runner: f}).Configure(ctx, ""); !errors.As(err, &fb) {
		t.Errorf("unapproved driver: %v", err)
	}
	if _, err := (&Runsc{Root: "/run/r", Runner: f, Policy: NvproxyPolicy{Override: true}}).Configure(ctx, ""); err != nil {
		t.Errorf("override: %v", err)
	}
}

func TestNvproxyOverrideKeepsApprovedMapping(t *testing.T) {
	c, err := NvproxyPolicy{Override: true}.Resolve(PinnedHostDriver)
	want := NvproxyChoice{HostDriver: PinnedHostDriver, Flag: PinnedNvproxyABI, ABI: PinnedNvproxyABI, Forced: true, Overridden: true}
	if err != nil || c != want {
		t.Errorf("override on the pin: %+v %v", c, err)
	}
	c, err = NvproxyPolicy{Override: true}.Resolve(PinnedNvproxyABI)
	if err != nil || c.Flag != "" || !c.Overridden || c.ABI != PinnedNvproxyABI {
		t.Errorf("override on 07: %+v %v", c, err)
	}
}

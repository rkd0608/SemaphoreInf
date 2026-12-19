package agent

import (
	"slices"
	"testing"

	"github.com/semaphoreinf/platform/pkg/agent/snapshot"
)

func TestSandboxRuntimeFromEnv(t *testing.T) {
	for v, want := range map[string]string{"": "", "runsc": "runsc", " runsc-nvproxy ": "runsc-nvproxy"} {
		t.Setenv(SandboxRuntimeEnv, v)
		s, err := SandboxRuntimeFromEnv()
		if err != nil || s.Docker != want {
			t.Errorf("%q: %+v %v", v, s, err)
		}
	}
	for _, bad := range []string{"runc", "Runsc", "run sc", "/usr/bin/runsc"} {
		t.Setenv(SandboxRuntimeEnv, bad)
		if _, err := SandboxRuntimeFromEnv(); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestSandboxRuntimeApplies(t *testing.T) {
	on := SandboxRuntime{Docker: "runsc"}
	cases := []struct {
		shared, catalog bool
		gpus            int
		want            bool
	}{
		{true, false, 1, true},
		{true, false, 0, false}, // CPU containers are unchanged for now
		{true, true, 1, false},  // catalog engines keep runc (option E)
		{false, false, 8, false},
	}
	for _, c := range cases {
		if got := on.Applies(c.shared, c.catalog, c.gpus); got != c.want {
			t.Errorf("%+v: %v", c, got)
		}
	}
	if (SandboxRuntime{}).Applies(true, false, 1) {
		t.Error("off runtime applies")
	}
	if args := on.DockerArgs(true, false, 2); !slices.Equal(args, []string{"--runtime", "runsc"}) {
		t.Errorf("args %v", args)
	}
	if args := on.DockerArgs(false, false, 2); args != nil {
		t.Errorf("dedicated host args %v", args)
	}
}

func TestVerifySandboxRuntime(t *testing.T) {
	on := SandboxRuntime{Docker: "runsc"}
	runsc := []byte(`[{"HostConfig":{"Runtime":"runsc"}}]`)
	runc := []byte(`[{"HostConfig":{"Runtime":"runc"}}]`)
	if err := on.VerifySandboxRuntime(runsc, true, false, 1); err != nil {
		t.Error(err)
	}
	if err := on.VerifySandboxRuntime(runc, true, false, 1); err == nil {
		t.Error("customer GPU container on runc accepted")
	}
	if err := on.VerifySandboxRuntime(runc, true, true, 1); err != nil {
		t.Errorf("catalog engine on runc: %v", err)
	}
	if err := on.VerifySandboxRuntime([]byte(`[{"HostConfig":{"Runtime":"kata"}}]`), false, false, 1); err == nil {
		t.Error("unexpected runtime accepted")
	}
	if err := (SandboxRuntime{}).VerifySandboxRuntime([]byte(`[{"HostConfig":{}}]`), true, false, 1); err != nil {
		t.Errorf("default runtime with sandbox off: %v", err)
	}
	for _, bad := range []string{"{", "[]", `[{},{}]`} {
		if err := on.VerifySandboxRuntime([]byte(bad), true, false, 1); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestSandboxRuntimeCheckHost(t *testing.T) {
	t.Setenv(SandboxRuntimeEnv, "runsc")
	t.Setenv(NvproxyDriverOverrideEnv, "")
	t.Setenv(NvproxyDriverVersionEnv, "")
	s, err := SandboxRuntimeFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	forced := []byte(`{"userns-remap":"default","runtimes":{"runsc":{"path":"/usr/local/bin/runsc","runtimeArgs":["--nvproxy=true","--platform=systrap","--nvproxy-driver-version=595.112.07"]}}}`)
	native := []byte(`{"runtimes":{"runsc":{"path":"/usr/local/bin/runsc","runtimeArgs":["--nvproxy=true"]}}}`)
	if c, err := s.CheckHost("595.112.13", forced); err != nil || !c.Forced || c.ABI != "595.112.07" {
		t.Errorf("pinned driver: %+v %v", c, err)
	}
	if _, err := s.CheckHost("595.112.13", native); err == nil {
		t.Error("pinned driver without the ABI flag accepted")
	}
	if _, err := s.CheckHost("595.112.07", native); err != nil {
		t.Errorf("native 07: %v", err)
	}
	if _, err := s.CheckHost("595.112.07", forced); err == nil {
		t.Error("native driver with a forced ABI accepted")
	}
	if _, err := s.CheckHost("580.196.11", native); err == nil {
		t.Error("unapproved driver accepted")
	}
	for _, bad := range []string{"{", `{"runtimes":{}}`} {
		if _, err := s.CheckHost("595.112.13", []byte(bad)); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	t.Setenv(NvproxyDriverOverrideEnv, "1")
	t.Setenv(NvproxyDriverVersionEnv, "580.196.11")
	s, _ = SandboxRuntimeFromEnv()
	over := []byte(`{"runtimes":{"runsc":{"runtimeArgs":["--nvproxy-driver-version=580.196.11"]}}}`)
	if c, err := s.CheckHost("580.196.13", over); err != nil || !c.Overridden {
		t.Errorf("override: %+v %v", c, err)
	}
	if c, err := (SandboxRuntime{}).CheckHost("580.196.11", nil); err != nil || c.ABI != "" {
		t.Errorf("sandbox off: %+v %v", c, err)
	}
}

func TestSandboxRuntimeCheckHostOverrideAndSplitFlag(t *testing.T) {
	s := SandboxRuntime{Docker: "runsc", Nvproxy: snapshot.NvproxyPolicy{Override: true}}
	native := []byte(`{"runtimes":{"runsc":{"runtimeArgs":["--nvproxy=true"]}}}`)
	if _, err := s.CheckHost("595.112.13", native); err == nil {
		t.Error("override on the pinned driver accepted a runtime without the 07 ABI")
	}
	split := []byte(`{"runtimes":{"runsc":{"runtimeArgs":["--nvproxy=true","--nvproxy-driver-version","595.112.07"]}}}`)
	if c, err := s.CheckHost("595.112.13", split); err != nil || !c.Overridden || c.Flag != "595.112.07" {
		t.Errorf("split flag: %+v %v", c, err)
	}
	dangling := []byte(`{"runtimes":{"runsc":{"runtimeArgs":["--nvproxy-driver-version"]}}}`)
	if _, err := s.CheckHost("595.112.13", dangling); err == nil {
		t.Error("flag without a value accepted")
	}
	twice := []byte(`{"runtimes":{"runsc":{"runtimeArgs":["-nvproxy-driver-version=595.112.07","--nvproxy-driver-version","595.112.13"]}}}`)
	if _, err := s.CheckHost("595.112.13", twice); err == nil {
		t.Error("two ABI flags accepted")
	}
}

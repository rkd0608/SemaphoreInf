package agent

import (
	"slices"
	"testing"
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

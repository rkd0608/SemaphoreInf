package agent

import (
	"github.com/semaphoreinf/platform/pkg/appspec"
	"strings"
	"testing"
)

func TestSharedContainerEffectiveDiskScratchLogsAndOwnership(t *testing.T) {
	makeGood := func() containerInspection {
		c := goodInspection()
		c.HostConfig.StorageOpt = map[string]string{"size": "2048m"}
		c.HostConfig.LogConfig.Type = "local"
		c.HostConfig.LogConfig.Config = map[string]string{"max-size": "1m", "max-file": "2"}
		c.Config.Labels = map[string]string{"semaphore.agent": "a"}
		return c
	}
	limits := testLimits
	limits.DiskMB = 2048
	labels := map[string]string{"semaphore.agent": "a"}
	if err := verifySharedContainer(makeGood(), limits, false, false, labels); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*containerInspection){"disk missing": func(c *containerInspection) { c.HostConfig.StorageOpt = nil }, "disk oversized": func(c *containerInspection) { c.HostConfig.StorageOpt["size"] = "4096m" }, "logs unlimited": func(c *containerInspection) { delete(c.HostConfig.LogConfig.Config, "max-file") }, "wrong owner": func(c *containerInspection) { c.Config.Labels["semaphore.agent"] = "sibling" }} {
		t.Run(name, func(t *testing.T) {
			c := makeGood()
			mutate(&c)
			if verifySharedContainer(c, limits, false, false, labels) == nil {
				t.Fatal("effective container escape accepted")
			}
		})
	}
	c := makeGood()
	c.HostConfig.Tmpfs = map[string]string{"/tmp": "rw,nosuid,nodev,size=128m"}
	if err := verifySharedContainer(c, limits, true, false, labels); err != nil {
		t.Fatal(err)
	}
	c.HostConfig.Tmpfs["/tmp"] = "rw,nosuid,nodev,size=256m"
	if verifySharedContainer(c, limits, true, false, labels) == nil {
		t.Fatal("scratch bound ignored")
	}
	c = makeGood()
	if verifySharedContainer(c, limits, false, true, labels) == nil {
		t.Fatal("secret logs accepted")
	}
	c.HostConfig.LogConfig.Type = "none"
	if err := verifySharedContainer(c, limits, false, true, labels); err != nil {
		t.Fatal(err)
	}
	strict := profileSpec(&appspec.Process{Strict: true})
	if pairs(containerProfileArgs(strict, limits), "--storage-opt", "size=2048m") {
		t.Fatal("read-only profile needs no writable layer quota")
	}
	if !pairs(containerProfileArgs(profileSpec(nil), limits), "--storage-opt", "size=2048m") {
		t.Fatal("writable layer not bounded")
	}
	for _, prefix := range []string{"sema-app-" + strings.Repeat("a", 32), "sema-a-" + strings.Repeat("b", 40)} {
		if !ownedSecretVolume.MatchString(prefix+"-secrets") || !ownedEgressNetwork.MatchString(prefix+"-net") {
			t.Fatal("owned shared auxiliary resource cannot be reaped")
		}
	}
	if ownedSecretVolume.MatchString("sema-a-../../sibling-secrets") {
		t.Fatal("unsafe name accepted")
	}
}

func TestSharedHelpersRequireEffectiveBoundsAndNoGPUs(t *testing.T) {
	good := func() containerSnapshot {
		var s containerSnapshot
		s.Image = secretHelperConfig
		h := &s.profile.HostConfig
		h.Memory = 64 << 20
		h.MemorySwap = h.Memory
		h.ShmSize = 1 << 20
		h.NanoCpus = 125000000
		pids := int64(64)
		h.PidsLimit = &pids
		h.ReadonlyRootfs = true
		h.LogConfig.Type = "none"
		h.CapDrop = []string{"ALL"}
		h.SecurityOpt = []string{"no-new-privileges=true"}
		s.profile.Config.Labels = map[string]string{"semaphore.agent": "one"}
		s.profile.Config.Env = []string{"NVIDIA_VISIBLE_DEVICES=void"}
		return s
	}
	labels := map[string]string{"semaphore.agent": "one"}
	if err := verifySharedHelperSnapshot(good(), labels); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*containerSnapshot){"missing memory": func(s *containerSnapshot) { s.profile.HostConfig.Memory = 0 }, "GPU request": func(s *containerSnapshot) {
		s.profile.HostConfig.DeviceRequests = []containerDeviceRequest{{Count: -1}}
	}, "wrong image": func(s *containerSnapshot) { s.Image = "sha256:" + strings.Repeat("a", 64) }, "wrong owner": func(s *containerSnapshot) { s.profile.Config.Labels["semaphore.agent"] = "sibling" }} {
		t.Run(name, func(t *testing.T) {
			s := good()
			mutate(&s)
			if verifySharedHelperSnapshot(s, labels) == nil {
				t.Fatal("unbounded/unowned helper accepted")
			}
		})
	}
}

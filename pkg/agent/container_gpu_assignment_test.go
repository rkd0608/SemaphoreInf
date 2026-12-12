package agent

import (
	"testing"
)

func TestContainerGPURequestsCannotExposeUnassignedDevices(t *testing.T) {
	const first = "GPU-00000000-1234-1234-1234-123456789abc"
	const second = "GPU-00000001-1234-1234-1234-123456789abc"
	good := func() containerInspection {
		var c containerInspection
		c.Config.Env = []string{"NVIDIA_VISIBLE_DEVICES=" + first}
		c.HostConfig.DeviceRequests = []containerDeviceRequest{{Driver: "nvidia", DeviceIDs: []string{first}, Capabilities: [][]string{{"gpu"}}}}
		return c
	}
	if err := verifyContainerGPUAssignment(good(), []string{first}); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*containerInspection){
		"all devices":     func(c *containerInspection) { c.HostConfig.DeviceRequests[0].Count = -1 },
		"wrong device":    func(c *containerInspection) { c.HostConfig.DeviceRequests[0].DeviceIDs = []string{second} },
		"extra device":    func(c *containerInspection) { c.HostConfig.DeviceRequests[0].DeviceIDs = []string{first, second} },
		"missing request": func(c *containerInspection) { c.HostConfig.DeviceRequests = nil },
		"extra request": func(c *containerInspection) {
			c.HostConfig.DeviceRequests = append(c.HostConfig.DeviceRequests, c.HostConfig.DeviceRequests[0])
		},
		"custom driver": func(c *containerInspection) { c.HostConfig.DeviceRequests[0].Driver = "custom" },
		"driver options": func(c *containerInspection) {
			c.HostConfig.DeviceRequests[0].Options = map[string]string{"devices": "all"}
		},
		"image exposes all":           func(c *containerInspection) { c.Config.Env = []string{"NVIDIA_VISIBLE_DEVICES=all"} },
		"environment exposes sibling": func(c *containerInspection) { c.Config.Env = []string{"NVIDIA_VISIBLE_DEVICES=" + second} },
	} {
		t.Run(name, func(t *testing.T) {
			c := good()
			change(&c)
			if err := verifyContainerGPUAssignment(c, []string{first}); err == nil {
				t.Fatal("unsafe device exposure accepted")
			}
		})
	}
	if err := verifyContainerGPUAssignment(good(), nil); err == nil {
		t.Fatal("CPU allocation exposed GPU")
	}
	var cpu containerInspection
	cpu.Config.Env = []string{"NVIDIA_VISIBLE_DEVICES=void"}
	if err := verifyContainerGPUAssignment(cpu, nil); err != nil {
		t.Fatal(err)
	}
	duplicate := good()
	duplicate.HostConfig.DeviceRequests[0].DeviceIDs = []string{first, first}
	if err := verifyContainerGPUAssignment(duplicate, []string{first, second}); err == nil {
		t.Fatal("duplicate device obscured missing GPU")
	}
}

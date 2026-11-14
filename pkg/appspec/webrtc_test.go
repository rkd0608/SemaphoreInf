package appspec

import (
	"strings"
	"testing"
)

// Digests of the shipped examples computed by the code before the webrtc section existed
// (commit 744c860). Adding the optional section must not move any of them.
func TestWebRTCSectionPreservesExistingDigests(t *testing.T) {
	pinned := map[string]string{
		"../../apps/examples/echo.json":       "07eb8a2c5d31c18ffe9e138ef29ded2623e3496c208fe189479ebfac99bbbe0c",
		"../../apps/examples/moshi.json":      "4ed343a0421dd9f260a96eec1144b1f6e6b7be99defea2c8751b6d5748c3bec9",
		"../../apps/examples/qwen3_omni.json": "359e19df4e83f87751a0fc17f7a184b4b2f18f590f8d520a76a238434011b92a",
	}
	for path, want := range pinned {
		spec, err := Load(path)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := spec.Digest(); err != nil || got != want {
			t.Fatalf("%s digest moved: %s %v", path, got, err)
		}
	}
	// A webrtc spec without the section also keeps its digest and still validates.
	m := valid()
	m["protocol"] = "webrtc"
	spec, err := parseMap(t, m)
	if err != nil || spec.WebRTC != nil {
		t.Fatalf("webrtc without section: %+v %v", spec.WebRTC, err)
	}
	before, err := spec.Digest()
	if err != nil {
		t.Fatal(err)
	}
	m["webrtc"] = map[string]any{"ice_udp_port": 40000}
	with, err := parseMap(t, m)
	if err != nil || with.WebRTC == nil || with.WebRTC.ICEUDPPort != 40000 {
		t.Fatalf("webrtc section: %+v %v", with.WebRTC, err)
	}
	after, err := with.Digest()
	if err != nil || after == before {
		t.Fatalf("the webrtc section must bind the digest: %v", err)
	}
}

func TestWebRTCSectionValidation(t *testing.T) {
	cases := map[string]func(map[string]any){
		"websocket protocol": func(m map[string]any) { m["protocol"] = "websocket" },
		"http_stream":        func(m map[string]any) { m["protocol"] = "http_stream" },
		"zero port":          func(m map[string]any) { m["webrtc"] = map[string]any{"ice_udp_port": 0} },
		"missing port":       func(m map[string]any) { m["webrtc"] = map[string]any{} },
		"high port":          func(m map[string]any) { m["webrtc"] = map[string]any{"ice_udp_port": 65536} },
		"unknown field":      func(m map[string]any) { m["webrtc"] = map[string]any{"ice_udp_port": 4000, "stun": "x"} },
		"null section":       func(m map[string]any) { m["webrtc"] = nil },
		"reserved env":       func(m map[string]any) { m["env"] = []string{WebRTCAdvertisedAddressEnv + "=1.2.3.4"} },
		"reserved env name":  func(m map[string]any) { m["env"] = []string{"SEMA_WEBRTC_OTHER=1"} },
	}
	for name, mutate := range cases {
		m := valid()
		m["protocol"] = "webrtc"
		m["webrtc"] = map[string]any{"ice_udp_port": 40000}
		mutate(m)
		if _, err := parseMap(t, m); err == nil {
			t.Fatalf("%s was accepted", name)
		}
	}
	// The ICE port may equal the signaling port: they are different transports.
	m := valid()
	m["protocol"] = "webrtc"
	m["webrtc"] = map[string]any{"ice_udp_port": m["port"]}
	if _, err := parseMap(t, m); err != nil {
		t.Fatalf("same-numbered UDP port refused: %v", err)
	}
}

func TestValidateHostedRequiresWebRTCSection(t *testing.T) {
	m := valid()
	spec, err := parseMap(t, m)
	if err != nil || spec.ValidateHosted() != nil {
		t.Fatalf("hosted websocket refused: %v", err)
	}
	m["protocol"] = "webrtc"
	spec, err = parseMap(t, m)
	if err != nil {
		t.Fatal(err)
	}
	if err := spec.ValidateHosted(); err == nil || !strings.Contains(err.Error(), "ice_udp_port") {
		t.Fatalf("hosted webrtc without section: %v", err)
	}
	m["webrtc"] = map[string]any{"ice_udp_port": 40000}
	spec, err = parseMap(t, m)
	if err != nil || spec.ValidateHosted() != nil {
		t.Fatalf("hosted webrtc with section: %v", err)
	}
	spec.Port = 0
	if spec.ValidateHosted() == nil {
		t.Fatal("ValidateHosted skipped base validation")
	}
}

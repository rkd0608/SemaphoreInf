package agent

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/appspec"
)

func webrtcSpec(t *testing.T) appspec.Spec {
	t.Helper()
	spec := echoSpec(t)
	spec.Protocol = "webrtc"
	spec.WebRTC = &appspec.WebRTC{ICEUDPPort: 40000}
	return spec
}

func freeUDPPort(t *testing.T) int {
	t.Helper()
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := conn.LocalAddr().(*net.UDPAddr).Port
	_ = conn.Close()
	return port
}

func TestICEBindingRequiredExactlyForWebRTCSection(t *testing.T) {
	spec := webrtcSpec(t)
	good := &ICEBinding{AdvertisedAddress: "10.0.1.7", HostUDPPort: 40000}
	if _, err := NewAppReplica(spec, AppReplicaOptions{HostPort: 8765}); err == nil || !strings.Contains(err.Error(), "no ICE UDP port") {
		t.Fatalf("webrtc section without binding: %v", err)
	}
	if _, err := NewAppReplica(spec, AppReplicaOptions{HostPort: spec.Port, DevCommand: true, ICE: good}); err == nil {
		t.Fatal("development command accepted an ICE binding")
	}
	if _, err := newAppReplica(spec, AppReplicaOptions{HostPort: spec.Port, ICE: good}, true); err == nil {
		t.Fatal("contained entry accepted an ICE binding")
	}
	for _, bad := range []ICEBinding{
		{AdvertisedAddress: "worker.internal", HostUDPPort: 40000},
		{AdvertisedAddress: "0.0.0.0", HostUDPPort: 40000},
		{AdvertisedAddress: "::", HostUDPPort: 40000},
		{AdvertisedAddress: "224.0.0.1", HostUDPPort: 40000},
		{AdvertisedAddress: "010.0.1.7", HostUDPPort: 40000},
		{AdvertisedAddress: "10.0.1.7", HostUDPPort: 0},
		{AdvertisedAddress: "10.0.1.7", HostUDPPort: 65536},
	} {
		if _, err := NewAppReplica(spec, AppReplicaOptions{HostPort: 8765, ICE: &bad}); err == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
	plain := echoSpec(t)
	if _, err := NewAppReplica(plain, AppReplicaOptions{HostPort: 8765, ICE: good}); err == nil {
		t.Fatal("websocket app accepted an ICE binding")
	}
	plain.Protocol = "webrtc"
	if _, err := NewAppReplica(plain, AppReplicaOptions{HostPort: 8765}); err != nil {
		t.Fatalf("base-tier webrtc spec without a section refused: %v", err)
	}
	// The binding is copied, so the caller cannot change a validated launch.
	r, err := NewAppReplica(spec, AppReplicaOptions{HostPort: 8765, ICE: good})
	if err != nil {
		t.Fatal(err)
	}
	good.HostUDPPort = 1
	if r.opts.ICE.HostUDPPort != 40000 {
		t.Fatal("ICE binding aliased the caller's value")
	}
}

// recordingDocker answers create, network and container-profile inspection commands and
// records every invocation. The profile it reports complies with the default launch profile
// (CORE-02c) with no limits, which these argument tests do not set.
func recordingDocker(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	log := dir + "/calls"
	script := `#!/bin/sh
printf '%s\n' "$*" >> ` + log + `
case "$1" in
    create) printf '%064d\n' 1 ;;
    network) if [ "$2" = inspect ]; then echo true; fi ;;
    inspect) if [ "$#" = 4 ]; then printf '%s\n' '[{"Config":{"User":""},"HostConfig":{"SecurityOpt":["no-new-privileges=true"],"CapDrop":["CAP_NET_RAW","CAP_MKNOD","CAP_AUDIT_WRITE","CAP_SETFCAP","CAP_SYS_CHROOT"]},"Mounts":[]}]'; fi ;;
    *) ;;
esac
`
	if err := os.WriteFile(dir+"/docker", []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return dir + "/docker", log
}

func TestICEPublicationArguments(t *testing.T) {
	noop := func(context.Context, appcontrol.StartupPhase) error { return nil }
	t.Run("direct", func(t *testing.T) {
		docker, log := recordingDocker(t)
		r, err := NewAppReplica(webrtcSpec(t), AppReplicaOptions{
			HostPort: 18765, Docker: docker,
			ICE: &ICEBinding{AdvertisedAddress: "10.0.1.7", HostUDPPort: 41000},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := r.createContainer(t.Context(), noop, true); err != nil {
			t.Fatal(err)
		}
		calls := readCalls(t, log)
		for _, want := range []string{
			"--publish 127.0.0.1:18765:8765 --publish 10.0.1.7:41000:40000/udp",
			"--env SEMA_WEBRTC_ICE_UDP_PORT=40000 --env SEMA_WEBRTC_ADVERTISED_ADDRESS=10.0.1.7 --env SEMA_WEBRTC_ADVERTISED_PORT=41000",
		} {
			if !strings.Contains(calls, want) {
				t.Fatalf("create lacks %q:\n%s", want, calls)
			}
		}
	})
	t.Run("ipv6", func(t *testing.T) {
		docker, log := recordingDocker(t)
		r, err := NewAppReplica(webrtcSpec(t), AppReplicaOptions{
			HostPort: 18765, Docker: docker,
			ICE: &ICEBinding{AdvertisedAddress: "fd00::7", HostUDPPort: 41000},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := r.createContainer(t.Context(), noop, true); err != nil {
			t.Fatal(err)
		}
		if calls := readCalls(t, log); !strings.Contains(calls, "--publish [fd00::7]:41000:40000/udp") {
			t.Fatalf("ipv6 publish:\n%s", calls)
		}
	})
	t.Run("isolated", func(t *testing.T) {
		docker, log := recordingDocker(t)
		r, err := NewAppReplica(webrtcSpec(t), AppReplicaOptions{
			HostPort: 18765, Docker: docker, IsolateEgress: true,
			ICE: &ICEBinding{AdvertisedAddress: "10.0.1.7", HostUDPPort: 41000},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := r.createContainer(t.Context(), noop, true); err != nil {
			t.Fatal(err)
		}
		// Placement verification fails against this fake; the forwarder create is what matters.
		_ = r.startEgressForwarder(t.Context())
		calls := readCalls(t, log)
		var app, forwarder string
		for _, line := range strings.Split(calls, "\n") {
			switch {
			case strings.HasPrefix(line, "create ") && strings.Contains(line, egressForwarderLabel):
				forwarder = line
			case strings.HasPrefix(line, "create "):
				app = line
			}
		}
		if strings.Contains(app, "--publish") || !strings.Contains(app, "--env SEMA_WEBRTC_ADVERTISED_PORT=41000") {
			t.Fatalf("isolated app must publish nothing and still receive the advertised values:\n%s", app)
		}
		if !strings.Contains(forwarder, "--publish 10.0.1.7:41000:9001/udp") || !strings.Contains(calls, "asyncio.run(main())\n 8765 40000\n") {
			t.Fatalf("forwarder must publish the ICE port and relay to the app's declared port:\n%s", forwarder)
		}
	})
}

func readCalls(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// iceFixture serves health on PORT and echoes each UDP datagram on the declared ICE port with
// the advertised address and port it was launched with.
const iceFixture = `import json, os, socket, threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
class Health(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass
    def do_GET(self):
        self.send_response(200 if self.path == "/health" else 404)
        self.send_header("Content-Length", "0")
        self.end_headers()
def udp():
    sock = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    sock.bind(("0.0.0.0", int(os.environ["SEMA_WEBRTC_ICE_UDP_PORT"])))
    while True:
        data, peer = sock.recvfrom(65536)
        sock.sendto(json.dumps({"echo": data.decode(), "address": os.environ["SEMA_WEBRTC_ADVERTISED_ADDRESS"],
            "port": os.environ["SEMA_WEBRTC_ADVERTISED_PORT"]}).encode(), peer)
threading.Thread(target=udp, daemon=True).start()
ThreadingHTTPServer(("0.0.0.0", int(os.environ["PORT"])), Health).serve_forever()
`

func TestAppReplicaDockerWebRTCICE(t *testing.T) {
	if os.Getenv("SEMA_TEST_DOCKER") != "1" {
		t.Skip("set SEMA_TEST_DOCKER=1 for actual WebRTC ICE publication")
	}
	for _, isolate := range []bool{false, true} {
		t.Run("isolate="+strconv.FormatBool(isolate), func(t *testing.T) {
			spec := webrtcSpec(t)
			spec.Command = []string{"python", "-u", "-c", iceFixture}
			spec.Env = []string{"PORT=8765"}
			hostUDP := freeUDPPort(t)
			label := map[string]string{"semaphore.verification": "core03b-ice"}
			replica, err := NewAppReplica(spec, AppReplicaOptions{
				HostPort: freePort(t), Labels: label, IsolateEgress: isolate,
				ICE: &ICEBinding{AdvertisedAddress: "127.0.0.1", HostUDPPort: hostUDP},
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				if err := replica.Close(ctx); err != nil {
					t.Errorf("close: %v", err)
				}
				out, err := exec.Command("docker", "ps", "--all", "--quiet", "--filter", "label=semaphore.replica="+replica.name).CombinedOutput()
				if err != nil || strings.TrimSpace(string(out)) != "" {
					t.Errorf("owned container leaked: %s %v", out, err)
				}
			})
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
			defer cancel()
			if err := replica.Start(ctx); err != nil || !replica.Ready() {
				t.Fatalf("start: %v", err)
			}
			// Two peers each receive only their own replies through the published port.
			for _, peer := range []string{"peer-a", "peer-b"} {
				reply := udpRoundTrip(ctx, t, net.JoinHostPort("127.0.0.1", strconv.Itoa(hostUDP)), peer)
				if reply["echo"] != peer || reply["address"] != "127.0.0.1" || reply["port"] != strconv.Itoa(hostUDP) {
					t.Fatalf("%s reply %v", peer, reply)
				}
			}
		})
	}
}

func udpRoundTrip(ctx context.Context, t *testing.T, address, payload string) map[string]string {
	t.Helper()
	conn, err := net.Dial("udp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	buf := make([]byte, 4096)
	for ctx.Err() == nil {
		if _, err := conn.Write([]byte(payload)); err != nil {
			t.Fatal(err)
		}
		_ = conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
		n, err := conn.Read(buf)
		if err != nil {
			continue // the app or forwarder may still be binding; UDP gives no handshake
		}
		var reply map[string]string
		if err := json.Unmarshal(buf[:n], &reply); err != nil {
			t.Fatalf("reply %q: %v", buf[:n], err)
		}
		return reply
	}
	t.Fatalf("no UDP reply from %s", address)
	return nil
}

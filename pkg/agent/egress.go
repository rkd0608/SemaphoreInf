package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// Default-deny workload egress (CORE-02d). The app container joins only its own internal
// Docker network, which has no route to the host, instance metadata, peers, databases,
// external networks or upstream DNS. A platform forwarder joined to that network and to the
// default bridge publishes the declared app port on host loopback only, and can connect to
// nothing but the app container.

const (
	egressNetworkLabel   = "semaphore.replica-network"
	egressForwarderLabel = "semaphore.replica-forwarder"
	egressForwarderPort  = 9000
	egressAppAlias       = "app"
)

var ownedEgressNetwork = regexp.MustCompile(`^(sema-app-[0-9a-f]{32}|sema-a-[0-9a-f]{40})-net$`)

// egressForwarder relays each loopback connection to the app's declared port and nowhere else.
// With a second argument it also relays UDP datagrams from each worker peer to the app's ICE
// port through one upstream socket per peer, so replies return to the peer that sent them.
const egressForwarder = `import asyncio, socket, sys, time
port = int(sys.argv[1])
udp_port = int(sys.argv[2]) if len(sys.argv) > 2 else 0
MAX_PEERS = 256
PEER_IDLE_S = 60
def udp_relay(loop):
    front = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    front.bind(("0.0.0.0", 9001))
    front.setblocking(False)
    peers = {}
    def drop(peer):
        entry = peers.pop(peer, None)
        if entry is not None:
            loop.remove_reader(entry[0])
            entry[0].close()
    def reply(peer, sock):
        while True:
            try:
                data = sock.recv(65536)
            except (BlockingIOError, InterruptedError):
                return
            except OSError:
                drop(peer)
                return
            entry = peers.get(peer)
            if entry is None:
                return
            entry[1] = time.monotonic()
            try:
                front.sendto(data, peer)
            except OSError:
                pass
    def incoming():
        while True:
            try:
                data, peer = front.recvfrom(65536)
            except (BlockingIOError, InterruptedError):
                return
            except OSError:
                return
            entry = peers.get(peer)
            if entry is None:
                if len(peers) >= MAX_PEERS:
                    continue
                sock = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
                try:
                    sock.connect(("app", udp_port))
                except OSError:
                    sock.close()
                    continue
                sock.setblocking(False)
                entry = peers[peer] = [sock, time.monotonic()]
                loop.add_reader(sock, reply, peer, sock)
            entry[1] = time.monotonic()
            try:
                entry[0].send(data)
            except OSError:
                pass
    async def expire():
        while True:
            await asyncio.sleep(10)
            now = time.monotonic()
            for peer in [p for p, e in peers.items() if now - e[1] > PEER_IDLE_S]:
                drop(peer)
    loop.add_reader(front, incoming)
    return expire()
async def pipe(reader, writer):
    try:
        while True:
            data = await reader.read(65536)
            if not data:
                break
            writer.write(data)
            await writer.drain()
    except (ConnectionError, OSError):
        pass
    finally:
        try:
            writer.close()
        except OSError:
            pass
async def handle(reader, writer):
    try:
        upstream_reader, upstream_writer = await asyncio.open_connection("app", port)
    except OSError:
        writer.close()
        return
    await asyncio.gather(pipe(reader, upstream_writer), pipe(upstream_reader, writer))
async def main():
    server = await asyncio.start_server(handle, "0.0.0.0", 9000)
    if udp_port:
        expiry = asyncio.ensure_future(udp_relay(asyncio.get_running_loop()))  # noqa: F841 (held by this frame)
    await server.serve_forever()
asyncio.run(main())
`

func (r *AppReplica) egressNetworkName() string { return r.name + "-net" }

// createEgressNetwork makes the replica's network and returns the app's network flags. A
// network "none" app gets an internal network with no route out; any other app gets a bridge
// with a known interface name whose host firewall admits only the public internet.
func (r *AppReplica) createEgressNetwork(ctx context.Context) ([]string, error) {
	args := []string{"network", "create", "--driver", "bridge", "--label", egressNetworkLabel + "=" + r.name}
	if r.publicEgress() {
		iface, _ := egressBridge(r.name)
		args = append(args, "--opt", "com.docker.network.bridge.name="+iface)
	} else {
		args = append(args, "--internal")
	}
	for key, value := range r.opts.Labels {
		args = append(args, "--label", key+"="+value)
	}
	r.network = r.egressNetworkName()
	if _, err := r.docker(ctx, append(args, r.network)...); err != nil {
		return nil, fmt.Errorf("app replica: create workload network: %w", err)
	}
	if r.publicEgress() {
		if err := r.installEgressFirewall(ctx); err != nil {
			return nil, err
		}
	}
	return r.egressNetworkFlags(), nil
}

// egressNetworkFlags join the app to its replica network under the forwarder's alias.
func (r *AppReplica) egressNetworkFlags() []string {
	return append([]string{"--network", r.network, "--network-alias", egressAppAlias}, r.egressDNSFlags()...)
}

// startEgressForwarder publishes the app port on host loopback through the forwarder.
func (r *AppReplica) startEgressForwarder(ctx context.Context) error {
	name := r.name + "-egress-forwarder"
	args := []string{
		"create", "--name", name, "--platform", appspec.ExactImagePlatform,
		"--user", "65534:65534", "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"--log-driver", "none", "--publish", fmt.Sprintf("127.0.0.1:%d:%d", r.opts.HostPort, egressForwarderPort),
		"--label", egressForwarderLabel + "=" + r.name,
	}
	if r.opts.SharedHost {
		args = append(args, sharedHelperArgs()...)
	}
	relay := []string{strconv.Itoa(r.spec.Port)}
	if r.opts.ICE != nil {
		args = append(args, r.icePublish(egressForwarderUDPPort)...)
		relay = append(relay, strconv.Itoa(r.spec.WebRTC.ICEUDPPort))
	}
	for key, value := range r.opts.Labels {
		args = append(args, "--label", key+"="+value)
	}
	args = append(args, "--entrypoint", "python", "python@"+secretHelperManifest, "-I", "-B", "-c", egressForwarder)
	args = append(args, relay...)
	r.forwarder = name
	out, err := r.docker(ctx, args...)
	if err != nil {
		return fmt.Errorf("app replica: create egress forwarder: %w", err)
	}
	if id := strings.TrimSpace(out); dockerContainerID(id) {
		r.forwarder = id
	}
	if _, err := r.docker(ctx, "network", "connect", r.network, r.forwarder); err != nil {
		return fmt.Errorf("app replica: connect egress forwarder: %w", err)
	}
	if err := r.verifyEgressPlacement(ctx); err != nil {
		return err
	}
	if r.opts.SharedHost {
		if err := r.verifySharedHelper(ctx, r.forwarder); err != nil {
			return err
		}
	}
	if _, err := r.docker(ctx, "start", r.forwarder); err != nil {
		return fmt.Errorf("app replica: start egress forwarder: %w", err)
	}
	return nil
}

// verifyEgressPlacement checks the receipts: an internal network, the app on it alone, and the
// forwarder on it plus the default bridge.
func (r *AppReplica) verifyEgressPlacement(ctx context.Context) error {
	internal, err := r.docker(ctx, "network", "inspect", "--format", "{{.Internal}}", r.network)
	if err != nil || strings.TrimSpace(internal) != strconv.FormatBool(!r.publicEgress()) {
		return errors.New("app replica: workload network is not the declared kind")
	}
	if r.publicEgress() {
		iface, _ := egressBridge(r.name)
		name, err := r.docker(ctx, "network", "inspect", "--format", `{{index .Options "com.docker.network.bridge.name"}}`, r.network)
		if err != nil || strings.TrimSpace(name) != iface {
			return errors.New("app replica: workload bridge is not the firewalled interface")
		}
		if err := r.verifyEgressFirewall(ctx); err != nil {
			return err
		}
	}
	networks := func(container string) (map[string]json.RawMessage, error) {
		out, err := r.docker(ctx, "inspect", "--type", "container", "--format", "{{json .NetworkSettings.Networks}}", container)
		if err != nil {
			return nil, err
		}
		var got map[string]json.RawMessage
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			return nil, errors.New("app replica: invalid network receipt")
		}
		return got, nil
	}
	app, err := networks(r.container)
	if err != nil {
		return err
	}
	if _, ok := app[r.network]; !ok || len(app) != 1 {
		return errors.New("app replica: app container is not confined to its internal network")
	}
	dns, err := r.docker(ctx, "inspect", "--type", "container", "--format", "{{json .HostConfig.Dns}}", r.container)
	var servers []string
	want := r.egressDNSFlags()
	if err != nil || json.Unmarshal([]byte(dns), &servers) != nil || len(servers) != len(want)/2 {
		return errors.New("app replica: workload DNS differs from its egress policy")
	}
	for i, server := range servers {
		if want[2*i+1] != server {
			return errors.New("app replica: workload DNS differs from its egress policy")
		}
	}
	fwd, err := networks(r.forwarder)
	if err != nil {
		return err
	}
	if _, ok := fwd[r.network]; !ok || len(fwd) != 2 {
		return errors.New("app replica: egress forwarder placement differs")
	}
	return nil
}

// removeEgress removes the forwarder, then the network, after the app container is gone.
func (r *AppReplica) removeEgress(ctx context.Context) error {
	if r.forwarder != "" {
		filter := "id=" + r.forwarder
		if !dockerContainerID(r.forwarder) {
			filter = "label=" + egressForwarderLabel + "=" + r.name
		}
		out, err := r.docker(ctx, "ps", "--all", "--no-trunc", "--quiet", "--filter", filter)
		if err != nil {
			return err
		}
		for _, id := range strings.Fields(out) {
			if !dockerContainerID(id) {
				return errors.New("app replica: ambiguous egress forwarder receipt")
			}
			if _, err := r.docker(ctx, "rm", "--force", id); err != nil {
				return fmt.Errorf("app replica: remove egress forwarder: %w", err)
			}
		}
		r.forwarder = ""
	}
	if r.network != "" {
		out, err := r.docker(ctx, "network", "ls", "--quiet", "--filter", "label="+egressNetworkLabel+"="+r.name)
		if err != nil {
			return err
		}
		if strings.TrimSpace(out) != "" {
			if _, err := r.docker(ctx, "network", "rm", r.network); err != nil {
				// The firewall goes regardless: without its network it guards nothing, and a
				// retry must not depend on this removal having succeeded.
				_ = r.removeEgressFirewall(ctx)
				return fmt.Errorf("app replica: remove workload network: %w", err)
			}
		}
		r.network = ""
	}
	if r.publicEgress() && r.dockerManaged() && r.opts.IsolateEgress {
		if err := r.removeEgressFirewall(ctx); err != nil {
			return err
		}
	}
	return nil
}

// ReapEgressNetworks removes internal networks an earlier incarnation left, after its labelled
// containers were reaped. Only networks carrying both ownership labels are removed.
func ReapEgressNetworks(ctx context.Context, docker, label, value string) error {
	if docker == "" {
		docker = "docker"
	}
	if label == "" || value == "" || strings.ContainsAny(label+value, "=\r\n\x00") {
		return errors.New("reap: invalid network ownership label")
	}
	args := []string{"network", "ls", "--format", "{{.Name}}", "--filter", "label=" + label + "=" + value, "--filter", "label=" + egressNetworkLabel}
	out, err := runDocker(ctx, docker, args...)
	if err != nil {
		return err
	}
	for _, name := range strings.Fields(out) {
		if !ownedEgressNetwork.MatchString(name) {
			return errors.New("reap: ambiguous internal network listing")
		}
		if _, err := runDocker(ctx, docker, "network", "rm", name); err != nil {
			return err
		}
		// A public-egress network has a host firewall chain named for its replica; remove it
		// too. An internal network has none, and removing nothing is not an error.
		if err := removeEgressFirewall(ctx, strings.TrimSuffix(name, "-net")); err != nil {
			return err
		}
	}
	left, err := runDocker(ctx, docker, args...)
	if err != nil || strings.TrimSpace(left) != "" {
		return errors.New("reap: internal network removal unconfirmed")
	}
	return nil
}

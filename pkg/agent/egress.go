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

var ownedEgressNetwork = regexp.MustCompile(`^sema-app-[0-9a-f]{32}-net$`)

// egressForwarder relays each loopback connection to the app's declared port and nowhere else.
const egressForwarder = `import asyncio, sys
port = int(sys.argv[1])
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
    await server.serve_forever()
asyncio.run(main())
`

func (r *AppReplica) egressNetworkName() string { return r.name + "-net" }

// createEgressNetwork makes the replica's internal network and returns the app's network flags.
func (r *AppReplica) createEgressNetwork(ctx context.Context) ([]string, error) {
	args := []string{"network", "create", "--internal", "--driver", "bridge", "--label", egressNetworkLabel + "=" + r.name}
	for key, value := range r.opts.Labels {
		args = append(args, "--label", key+"="+value)
	}
	r.network = r.egressNetworkName()
	if _, err := r.docker(ctx, append(args, r.network)...); err != nil {
		return nil, fmt.Errorf("app replica: create internal network: %w", err)
	}
	return []string{"--network", r.network, "--network-alias", egressAppAlias}, nil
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
	for key, value := range r.opts.Labels {
		args = append(args, "--label", key+"="+value)
	}
	args = append(args, "--entrypoint", "python", "python@"+secretHelperManifest, "-I", "-B", "-c", egressForwarder, strconv.Itoa(r.spec.Port))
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
	if _, err := r.docker(ctx, "start", r.forwarder); err != nil {
		return fmt.Errorf("app replica: start egress forwarder: %w", err)
	}
	return nil
}

// verifyEgressPlacement checks the receipts: an internal network, the app on it alone, and the
// forwarder on it plus the default bridge.
func (r *AppReplica) verifyEgressPlacement(ctx context.Context) error {
	internal, err := r.docker(ctx, "network", "inspect", "--format", "{{.Internal}}", r.network)
	if err != nil || strings.TrimSpace(internal) != "true" {
		return errors.New("app replica: workload network is not internal")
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
				return fmt.Errorf("app replica: remove internal network: %w", err)
			}
		}
		r.network = ""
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
	}
	left, err := runDocker(ctx, docker, args...)
	if err != nil || strings.TrimSpace(left) != "" {
		return errors.New("reap: internal network removal unconfirmed")
	}
	return nil
}

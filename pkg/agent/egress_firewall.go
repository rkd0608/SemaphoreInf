package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// Public workload egress (ADR-069 revised). An app reaches the public internet by default, as on
// Modal, Cloud Run or Lambda. What it can never reach is decided on the host, outside the
// container, by one firewall chain per replica network:
//
//   - the cloud metadata endpoints and every link-local address (the worker's role credentials),
//   - every private, shared, loopback, reserved and multicast range: our VPC, API, database,
//     Nebius internal network and other replicas' networks on the same host,
//   - the host itself, on any of its addresses (INPUT is dropped for the replica's bridge),
//   - outbound SMTP (port 25), the usual spam path,
//
// and new outbound connections are rate-limited. IPv6 is dropped entirely for the bridge.
// Traffic inside the replica's own bridge (the loopback forwarder and the app) is untouched.
// Apps that declare network "none" keep the original internal network with no egress at all.

// blockedEgressIPv4 is every destination that is not the public internet.
var blockedEgressIPv4 = []string{
	"0.0.0.0/8",       // this network
	"10.0.0.0/8",      // private
	"100.64.0.0/10",   // carrier-grade NAT, also cloud internal ranges
	"127.0.0.0/8",     // loopback
	"169.254.0.0/16",  // link-local, including 169.254.169.254 metadata and the AWS resolver
	"172.16.0.0/12",   // private, including Docker bridges of other replicas
	"192.0.0.0/24",    // IETF protocol assignments
	"192.0.2.0/24",    // documentation
	"192.88.99.0/24",  // deprecated 6to4 relay anycast
	"192.168.0.0/16",  // private
	"198.18.0.0/15",   // benchmarking
	"198.51.100.0/24", // documentation
	"203.0.113.0/24",  // documentation
	"224.0.0.0/4",     // multicast
	"240.0.0.0/4",     // reserved and broadcast
}

// Outbound connection limits per replica. Generous for real workloads (API calls, model
// downloads, app-to-app sessions); low enough that a replica cannot scan or flood from our IPs.
const (
	egressNewConnRate  = "50/second"
	egressNewConnBurst = "200"
	egressUDPRate      = "2000/second" // packets: QUIC and DNS fit, a flood does not
	egressUDPBurst     = "4000"
	egressICMPRate     = "10/second"
	egressICMPBurst    = "20"
)

// platformPorts are worker ports no app has reason to call on any address: the gateway-only
// worker ingress and worker links. They are mutually authenticated already; this keeps an app
// from even reaching them through a NAT address the gateways share.
var platformPorts = []string{"18443", "18444"}

// egressPublicDNS are the resolvers a public-egress replica uses. The host's own resolvers sit
// on private or link-local addresses the firewall blocks, so the workload resolves publicly.
var egressPublicDNS = []string{"1.1.1.1", "8.8.8.8"}

// runFirewall runs iptables or ip6tables on the host. Tests replace it.
var runFirewall = func(ctx context.Context, tool string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, tool, args...).CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("%s %s: %w: %s", tool, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// egressBridge names the replica's bridge interface and firewall chain. Linux limits interface
// names to 15 bytes, so both derive from a digest of the replica name.
func egressBridge(replica string) (iface, chain string) {
	sum := sha256.Sum256([]byte(replica))
	id := hex.EncodeToString(sum[:])[:11]
	return "sema" + id, "SEMA-" + id
}

// publicEgress reports whether this replica may reach the public internet.
func (r *AppReplica) publicEgress() bool { return r.spec.Network != appspec.NetworkNone }

// egressDNSFlags are the app container's resolver flags.
func (r *AppReplica) egressDNSFlags() []string {
	if !r.publicEgress() {
		// Docker's embedded resolver otherwise forwards through the host even on an internal
		// network. Pin upstream DNS to the workload's own loopback namespace.
		return []string{"--dns", "127.0.0.1"}
	}
	var flags []string
	for _, server := range egressPublicDNS {
		flags = append(flags, "--dns", server)
	}
	return flags
}

// egressFirewallRules are the chain's rules, in order, for one replica bridge.
func egressFirewallRules(iface string) [][]string {
	rules := [][]string{{"-o", iface, "-j", "RETURN"}}
	for _, cidr := range blockedEgressIPv4 {
		rules = append(rules, []string{"-d", cidr, "-j", "DROP"})
	}
	for _, port := range platformPorts {
		rules = append(rules, []string{"-p", "tcp", "--dport", port, "-j", "DROP"})
	}
	return append(rules,
		[]string{"-p", "tcp", "--dport", "25", "-j", "DROP"},
		[]string{"-p", "udp", "-m", "limit", "--limit", egressUDPRate, "--limit-burst", egressUDPBurst, "-j", "RETURN"},
		[]string{"-p", "udp", "-j", "DROP"},
		[]string{"-p", "icmp", "-m", "limit", "--limit", egressICMPRate, "--limit-burst", egressICMPBurst, "-j", "RETURN"},
		[]string{"-p", "icmp", "-j", "DROP"},
		[]string{"-m", "conntrack", "--ctstate", "NEW", "-m", "limit", "--limit", egressNewConnRate, "--limit-burst", egressNewConnBurst, "-j", "RETURN"},
		[]string{"-m", "conntrack", "--ctstate", "NEW", "-j", "DROP"},
		[]string{"-j", "RETURN"},
	)
}

// installEgressFirewall builds the replica's chain and hooks it in before the app starts. Any
// failure is returned, so a replica never runs with public egress and no firewall.
func (r *AppReplica) installEgressFirewall(ctx context.Context) error {
	iface, chain := egressBridge(r.name)
	_ = r.removeEgressFirewall(ctx) // a previous agent may have left the same replica's rules
	if _, err := runFirewall(ctx, "iptables", "-w", "-N", chain); err != nil {
		return fmt.Errorf("app replica: create egress chain: %w", err)
	}
	for _, rule := range egressFirewallRules(iface) {
		if _, err := runFirewall(ctx, "iptables", append([]string{"-w", "-A", chain}, rule...)...); err != nil {
			return fmt.Errorf("app replica: egress rule: %w", err)
		}
	}
	steps := [][]string{
		{"iptables", "-w", "-I", "DOCKER-USER", "1", "-i", iface, "-j", chain},
		{"iptables", "-w", "-I", "INPUT", "1", "-i", iface, "-j", "DROP"},
		{"ip6tables", "-w", "-I", "FORWARD", "1", "-i", iface, "-j", "DROP"},
		{"ip6tables", "-w", "-I", "INPUT", "1", "-i", iface, "-j", "DROP"},
	}
	for _, step := range steps {
		if _, err := runFirewall(ctx, step[0], step[1:]...); err != nil {
			return fmt.Errorf("app replica: hook egress firewall: %w", err)
		}
	}
	return r.verifyEgressFirewall(ctx)
}

// verifyEgressFirewall checks every hook and rule is present on the host.
func (r *AppReplica) verifyEgressFirewall(ctx context.Context) error {
	iface, chain := egressBridge(r.name)
	checks := [][]string{
		{"iptables", "-w", "-C", "DOCKER-USER", "-i", iface, "-j", chain},
		{"iptables", "-w", "-C", "INPUT", "-i", iface, "-j", "DROP"},
		{"ip6tables", "-w", "-C", "FORWARD", "-i", iface, "-j", "DROP"},
		{"ip6tables", "-w", "-C", "INPUT", "-i", iface, "-j", "DROP"},
	}
	for _, rule := range egressFirewallRules(iface) {
		checks = append(checks, append([]string{"iptables", "-w", "-C", chain}, rule...))
	}
	for _, check := range checks {
		if _, err := runFirewall(ctx, check[0], check[1:]...); err != nil {
			return errors.New("app replica: egress firewall is incomplete")
		}
	}
	return nil
}

// removeEgressFirewall unhooks and deletes the replica's chain. Rules already gone are fine.
func (r *AppReplica) removeEgressFirewall(ctx context.Context) error {
	return removeEgressFirewall(ctx, r.name)
}

// removeEgressFirewall removes a replica's chain and hooks by replica name, so the reaper can
// clean up after an agent that crashed before removing its own.
func removeEgressFirewall(ctx context.Context, replica string) error {
	iface, chain := egressBridge(replica)
	var failed error
	unhook := [][]string{
		{"iptables", "-w", "-D", "DOCKER-USER", "-i", iface, "-j", chain},
		{"iptables", "-w", "-D", "INPUT", "-i", iface, "-j", "DROP"},
		{"ip6tables", "-w", "-D", "FORWARD", "-i", iface, "-j", "DROP"},
		{"ip6tables", "-w", "-D", "INPUT", "-i", iface, "-j", "DROP"},
	}
	for _, step := range unhook {
		// Delete every copy: a crashed agent may have inserted a hook twice.
		for i := 0; i < 8; i++ {
			if _, err := runFirewall(ctx, step[0], step[1:]...); err != nil {
				break
			}
		}
	}
	if out, err := runFirewall(ctx, "iptables", "-w", "-F", chain); err != nil && !missingChain(out) {
		failed = err
	}
	if out, err := runFirewall(ctx, "iptables", "-w", "-X", chain); err != nil && !missingChain(out) {
		failed = err
	}
	return failed
}

func missingChain(out string) bool {
	out = strings.ToLower(out)
	return strings.Contains(out, "no chain") || strings.Contains(out, "does not exist") || strings.Contains(out, "not found")
}

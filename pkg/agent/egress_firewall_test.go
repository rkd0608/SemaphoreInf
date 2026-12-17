package agent

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// firewallLog records host firewall calls for unit tests. The Docker integration tests
// (SEMA_TEST_DOCKER=1, Linux) run the real iptables instead.
type firewallLog struct {
	mu    sync.Mutex
	calls []string
	fail  string
}

var fakeFirewall = &firewallLog{}

func init() {
	if os.Getenv("SEMA_TEST_DOCKER") != "1" {
		runFirewall = fakeFirewall.run
	}
}

func (f *firewallLog) run(_ context.Context, tool string, args ...string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	call := tool + " " + strings.Join(args, " ")
	f.calls = append(f.calls, call)
	if f.fail != "" && strings.Contains(call, f.fail) {
		return "iptables: injected failure", errors.New("injected")
	}
	// Deletions report "no rule" so removal loops end.
	if strings.Contains(call, " -D ") {
		return "iptables: Bad rule (does a matching rule exist in that chain?).", errors.New("exit 1")
	}
	return "", nil
}

func (f *firewallLog) reset(fail string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls, f.fail = nil, fail
	return nil
}

func (f *firewallLog) snapshot() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.calls, "\n")
}

func egressReplica(t *testing.T, network string) (*AppReplica, string) {
	t.Helper()
	docker, log := recordingDocker(t)
	spec := echoSpec(t)
	spec.Network = network
	r, err := NewAppReplica(spec, AppReplicaOptions{HostPort: 18765, Docker: docker, IsolateEgress: true})
	if err != nil {
		t.Fatal(err)
	}
	return r, log
}

func TestPublicEgressNetworkIsAFirewalledBridgeWithPublicDNS(t *testing.T) {
	fakeFirewall.reset("")
	r, log := egressReplica(t, "")
	flags, err := r.createEgressNetwork(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	iface, chain := egressBridge(r.name)
	if len(iface) > 15 || !strings.HasPrefix(chain, "SEMA-") {
		t.Fatalf("interface %q must fit Linux's 15 bytes; chain %q", iface, chain)
	}
	calls := readCalls(t, log)
	if strings.Contains(calls, "--internal") || !strings.Contains(calls, "--opt com.docker.network.bridge.name="+iface) {
		t.Fatalf("public egress needs a named, non-internal bridge:\n%s", calls)
	}
	if got := strings.Join(flags, " "); got != "--network "+r.network+" --network-alias app --dns 1.1.1.1 --dns 8.8.8.8" {
		t.Fatalf("app network flags: %s", got)
	}
	fw := fakeFirewall.snapshot()
	for _, want := range []string{
		"iptables -w -N " + chain,
		"iptables -w -A " + chain + " -o " + iface + " -j RETURN",
		"iptables -w -A " + chain + " -d 169.254.0.0/16 -j DROP",
		"iptables -w -A " + chain + " -d 10.0.0.0/8 -j DROP",
		"iptables -w -A " + chain + " -d 172.16.0.0/12 -j DROP",
		"iptables -w -A " + chain + " -d 100.64.0.0/10 -j DROP",
		"iptables -w -A " + chain + " -p tcp --dport 25 -j DROP",
		"iptables -w -A " + chain + " -p tcp --dport 18443 -j DROP",
		"iptables -w -A " + chain + " -p tcp --dport 18444 -j DROP",
		"iptables -w -A " + chain + " -p udp -m limit --limit 2000/second --limit-burst 4000 -j RETURN",
		"iptables -w -A " + chain + " -p udp -j DROP",
		"iptables -w -A " + chain + " -p icmp -j DROP",
		"--ctstate NEW -m limit --limit 50/second",
		"iptables -w -I DOCKER-USER 1 -i " + iface + " -j " + chain,
		"iptables -w -I INPUT 1 -i " + iface + " -j DROP",
		"ip6tables -w -I FORWARD 1 -i " + iface + " -j DROP",
		"ip6tables -w -I INPUT 1 -i " + iface + " -j DROP",
		"iptables -w -C DOCKER-USER -i " + iface + " -j " + chain,
	} {
		if !strings.Contains(fw, want) {
			t.Fatalf("firewall lacks %q:\n%s", want, fw)
		}
	}
	// Intra-bridge traffic (forwarder to app) must be returned before any private-range drop.
	if strings.Index(fw, "-o "+iface+" -j RETURN") > strings.Index(fw, "-d 172.16.0.0/12 -j DROP") {
		t.Fatalf("intra-bridge return must precede the drops:\n%s", fw)
	}
	// The chain is complete before it is hooked in, so no packet sees a half-built chain.
	if strings.Index(fw, "-I DOCKER-USER") < strings.LastIndex(fw, "-A "+chain) {
		t.Fatalf("hook precedes the last rule:\n%s", fw)
	}
}

func TestLockedDownAppKeepsTheInternalNetworkAndNoFirewall(t *testing.T) {
	fakeFirewall.reset("")
	r, log := egressReplica(t, appspec.NetworkNone)
	flags, err := r.createEgressNetwork(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if calls := readCalls(t, log); !strings.Contains(calls, "--internal") || strings.Contains(calls, "bridge.name") {
		t.Fatalf("network none must stay internal:\n%s", calls)
	}
	if got := strings.Join(flags, " "); !strings.HasSuffix(got, "--dns 127.0.0.1") {
		t.Fatalf("network none DNS must stay in the namespace: %s", got)
	}
	if fw := fakeFirewall.snapshot(); fw != "" {
		t.Fatalf("network none touched the host firewall:\n%s", fw)
	}
}

func TestPublicEgressRefusesToStartWithoutItsFirewall(t *testing.T) {
	for _, fail := range []string{"-N SEMA-", "-d 169.254.0.0/16", "-I DOCKER-USER", "ip6tables -w -I INPUT", "-C INPUT"} {
		fakeFirewall.reset(fail)
		r, _ := egressReplica(t, appspec.NetworkInternet)
		if _, err := r.createEgressNetwork(t.Context()); err == nil {
			t.Errorf("replica network created although %q failed", fail)
		}
	}
	fakeFirewall.reset("")
}

func TestRemovingAPublicReplicaRemovesItsFirewall(t *testing.T) {
	fakeFirewall.reset("")
	r, _ := egressReplica(t, "")
	if _, err := r.createEgressNetwork(t.Context()); err != nil {
		t.Fatal(err)
	}
	fakeFirewall.reset("")
	iface, chain := egressBridge(r.name)
	if err := r.removeEgress(t.Context()); err != nil {
		t.Fatal(err)
	}
	fw := fakeFirewall.snapshot()
	for _, want := range []string{
		"iptables -w -D DOCKER-USER -i " + iface + " -j " + chain,
		"iptables -w -D INPUT -i " + iface + " -j DROP",
		"ip6tables -w -D FORWARD -i " + iface + " -j DROP",
		"iptables -w -F " + chain,
		"iptables -w -X " + chain,
	} {
		if !strings.Contains(fw, want) {
			t.Fatalf("removal lacks %q:\n%s", want, fw)
		}
	}
}

func TestEveryNonPublicRangeIsBlocked(t *testing.T) {
	blocked := strings.Join(blockedEgressIPv4, " ")
	for _, cidr := range []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "169.254.0.0/16", "127.0.0.0/8", "100.64.0.0/10", "224.0.0.0/4", "240.0.0.0/4", "0.0.0.0/8"} {
		if !strings.Contains(blocked, cidr) {
			t.Errorf("%s must be blocked", cidr)
		}
	}
}

func TestSpecNetworkValues(t *testing.T) {
	for _, value := range []string{"", appspec.NetworkInternet, appspec.NetworkNone} {
		spec := echoSpec(t)
		spec.Network = value
		if err := spec.Validate(); err != nil {
			t.Errorf("network %q refused: %v", value, err)
		}
	}
	spec := echoSpec(t)
	spec.Network = "host"
	if spec.Validate() == nil {
		t.Error(`network "host" accepted`)
	}
}

func TestReapingANetworkRemovesItsReplicasFirewall(t *testing.T) {
	fakeFirewall.reset("")
	if err := removeEgressFirewall(t.Context(), "sema-a-"+strings.Repeat("ab", 20)); err != nil {
		t.Fatal(err)
	}
	iface, chain := egressBridge("sema-a-" + strings.Repeat("ab", 20))
	fw := fakeFirewall.snapshot()
	if !strings.Contains(fw, "-D DOCKER-USER -i "+iface+" -j "+chain) || !strings.Contains(fw, "-X "+chain) {
		t.Fatalf("reap must remove the replica's firewall by name:\n%s", fw)
	}
}

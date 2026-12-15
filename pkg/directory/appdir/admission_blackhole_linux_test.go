//go:build linux

package appdir

import (
	"context"
	"fmt"
	"math"
	"net"
	"net/url"
	"os"
	"os/exec"
	"sync"
	"testing"
	"time"
)

// F4 drops database replies to the gateway pools while an independent observer
// continues checking C2 invariants. It requires an isolated NET_ADMIN container;
// never run this against an operator host's firewall.
func TestPgAdmissionBlackholeDuringC2(t *testing.T) {
	if os.Getenv("SEMA_ADMISSION_BLACKHOLE") != "1" {
		t.Skip("isolated Linux NET_ADMIN qualification only")
	}
	requireHarness(t)
	ctx := t.Context()
	f := newHarnessFixture(t, ctx, 2, 3)
	if err := f.admin.SetOrgSessionLimit(ctx, f.org, "", 4); err != nil {
		t.Fatal(err)
	}
	proxy := newDelayProxy(t, f.pgTarget(), 0)
	_, port, err := net.SplitHostPort(proxy.addr)
	if err != nil {
		t.Fatal(err)
	}
	// The proxy is only a routing boundary. Production Open installs fresh pool
	// hooks and Linux TCP_USER_TIMEOUT on both admission and liveness pools.
	dsn, err := url.Parse(f.admin.pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	dsn.Host = proxy.addr
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	gws := make([]*Gateway, 4)
	for i := range gws {
		s, err := Open(ctx, dsn.String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.Close)
		s.functionAdmission = f.admin.functionAdmission
		gws[i] = f.gateway(t, ctx, s, fmt.Sprintf("blackhole-%d", i), 10*time.Second)
		go func(g *Gateway) { _ = g.Run(runCtx) }(gws[i])
	}
	rule := []string{"INPUT", "-p", "tcp", "--sport", port, "-j", "DROP"}
	iptables := func(action string) error {
		out, err := exec.Command("iptables", append([]string{action}, rule...)...).CombinedOutput()
		if err != nil {
			return fmt.Errorf("iptables %s: %w: %s", action, err, out)
		}
		return nil
	}
	var fault sync.WaitGroup
	fault.Add(1)
	faultErr := make(chan error, 1)
	go func() {
		defer fault.Done()
		time.Sleep(5 * time.Second)
		if err := iptables("-A"); err != nil {
			faultErr <- err
			return
		}
		time.Sleep(25 * time.Second)
		faultErr <- iptables("-D")
	}()
	defer func() { fault.Wait(); _ = iptables("-D") }()
	// Independent observer stays reachable. Retain raw cumulative transaction
	// samples spanning the first breaker cycle after the rule is lifted.
	type txSample struct {
		Second       float64 `json:"second"`
		Transactions int64   `json:"transactions"`
	}
	var txSamples []txSample
	var txMu sync.Mutex
	observeCtx, stopObserve := context.WithCancel(ctx)
	var observer sync.WaitGroup
	observer.Add(1)
	began := time.Now()
	go func() {
		defer observer.Done()
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-observeCtx.Done():
				return
			case <-ticker.C:
			}
			n, err := f.dbTransactions(observeCtx)
			if err == nil {
				txMu.Lock()
				txSamples = append(txSamples, txSample{time.Since(began).Seconds(), n})
				txMu.Unlock()
			}
		}
	}()
	phase := stressPhase{Name: "C2 with 25s reply blackhole", OrgQuota: 4}
	runStressPhaseWithTimeout(t, ctx, f, gws, 800, 60*time.Second, 30*time.Second, &phase)
	stopObserve()
	observer.Wait()
	fault.Wait()
	if err := <-faultErr; err != nil {
		t.Fatal(err)
	}
	var opened int64
	for _, g := range gws {
		g.breaker.mu.Lock()
		opened += g.breaker.opened
		g.breaker.mu.Unlock()
	}
	if opened == 0 {
		t.Error("blackhole did not exercise the circuit breaker")
	}
	if phase.Violations != 0 || phase.SnapshotErrors != 0 || phase.Outcomes["admitted"] == 0 || phase.SetupAttempts.Max > 35000 {
		t.Errorf("blackhole invariants: %+v", phase)
	}
	if phase.AdmissionOutcomes["error"] > 0 {
		t.Errorf("untyped admission database failures: %v", phase.AdmissionOutcomes)
	}
	// Recovery is measured over a complete breaker cycle at the same offered
	// load. Compare two settled windows rather than the initial reconnect burst.
	var recovery []stressPhase
	for range 2 {
		p := stressPhase{Name: "recovered", OrgQuota: 4}
		runStressPhase(t, ctx, f, gws, 800, 2*time.Second, &p)
		recovery = append(recovery, p)
		if p.Violations != 0 || p.Outcomes["admitted"] == 0 {
			t.Errorf("recovery failed: %+v", p)
		}
	}
	final, err := f.snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if final.LiveSessions != 0 || final.HeldMismatch != 0 {
		t.Errorf("post-fault holds: %+v", final)
	}
	windowRate := func(from, to float64) float64 {
		var first, last *txSample
		for i := range txSamples {
			s := &txSamples[i]
			if s.Second >= from && s.Second <= to {
				if first == nil {
					first = s
				}
				last = s
			}
		}
		if first == nil || last == first {
			return math.NaN()
		}
		return float64(last.Transactions-first.Transactions) / (last.Second - first.Second)
	}
	base, recovered := windowRate(1, 5), windowRate(32, 35)
	if math.IsNaN(base) || math.IsNaN(recovered) || base <= 0 || recovered > 2*base {
		t.Errorf("database load did not return within one breaker cycle: baseline %.1f recovered %.1f tx/s", base, recovered)
	}
	writeResult(t, "f4-blackhole-c2", map[string]any{"phase": phase, "breaker_openings": opened, "recovery": recovery, "final": final, "transaction_samples": txSamples})
}

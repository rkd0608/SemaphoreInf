package metrics_test

import (
	"net/netip"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"go.yaml.in/yaml/v3"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/gateway"
	"github.com/semaphoreinf/platform/pkg/turnrelay"
)

const alertsFile = "../../infra/monitoring/alerts.yml"

type ruleFile struct {
	Groups []struct {
		Name  string `yaml:"name"`
		Rules []struct {
			Alert       string            `yaml:"alert"`
			Expr        string            `yaml:"expr"`
			For         string            `yaml:"for"`
			Labels      map[string]string `yaml:"labels"`
			Annotations map[string]string `yaml:"annotations"`
		} `yaml:"rules"`
	} `yaml:"groups"`
}

// recorder notes the metric names collectors describe, so rules can be checked against the
// metrics the platform actually registers.
type recorder struct{ names map[string]bool }

var fqName = regexp.MustCompile(`fqName: "([a-zA-Z0-9_:]+)"`)

func (r recorder) Register(c prometheus.Collector) error {
	ch := make(chan *prometheus.Desc, 64)
	go func() { c.Describe(ch); close(ch) }()
	for d := range ch {
		if m := fqName.FindStringSubmatch(d.String()); m != nil {
			r.names[m[1]] = true
		}
	}
	return nil
}

func (r recorder) MustRegister(cs ...prometheus.Collector) {
	for _, c := range cs {
		_ = r.Register(c)
	}
}
func (recorder) Unregister(prometheus.Collector) bool { return true }

func platformMetricNames(t *testing.T) map[string]bool {
	t.Helper()
	r := recorder{names: map[string]bool{}}
	if _, err := gateway.NewAppMetrics(r); err != nil {
		t.Fatal(err)
	}
	if _, err := appdir.NewControllerMetrics(r); err != nil {
		t.Fatal(err)
	}
	if _, err := appdir.NewAgentMetrics(r); err != nil {
		t.Fatal(err)
	}
	relay, err := turnrelay.New(turnrelay.Config{
		PublicHost: "relay.test", ListenIP: netip.MustParseAddr("127.0.0.1"),
		RelayIP: netip.MustParseAddr("127.0.0.1"), PortMin: 40000, PortMax: 40001,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := turnrelay.RegisterMetrics(r, relay); err != nil {
		t.Fatal(err)
	}
	return r.names
}

var metricRef = regexp.MustCompile(`semaphore_[a-z0-9_]+`)

// The alert rules (OPS-04: authority loss, stalled teardown, failure spikes, settlement
// drift) are complete and name only metrics the platform registers.
func TestAlertRulesNameRegisteredMetrics(t *testing.T) {
	raw, err := os.ReadFile(alertsFile)
	if err != nil {
		t.Fatal(err)
	}
	var file ruleFile
	dec := yaml.NewDecoder(strings.NewReader(string(raw)))
	dec.KnownFields(true)
	if err := dec.Decode(&file); err != nil {
		t.Fatalf("alerts.yml: %v", err)
	}
	names := platformMetricNames(t)
	seen := map[string]bool{}
	covered := map[string]bool{}
	for _, g := range file.Groups {
		if g.Name == "" || len(g.Rules) == 0 {
			t.Fatalf("group %q is empty or unnamed", g.Name)
		}
		for _, r := range g.Rules {
			if r.Alert == "" || r.Expr == "" || seen[r.Alert] {
				t.Fatalf("rule %q: alert name and expression required, names unique", r.Alert)
			}
			seen[r.Alert] = true
			if sev := r.Labels["severity"]; sev != "page" && sev != "ticket" {
				t.Fatalf("%s: severity %q, want page or ticket", r.Alert, sev)
			}
			if r.Annotations["summary"] == "" || r.Annotations["description"] == "" {
				t.Fatalf("%s: summary and description required", r.Alert)
			}
			if r.For != "" {
				if _, err := time.ParseDuration(r.For); err != nil {
					t.Fatalf("%s: for %q: %v", r.Alert, r.For, err)
				}
			}
			refs := metricRef.FindAllString(r.Expr, -1)
			if len(refs) == 0 {
				t.Fatalf("%s names no platform metric", r.Alert)
			}
			for _, ref := range refs {
				base := ref
				for _, suffix := range []string{"_bucket", "_count", "_sum"} {
					base = strings.TrimSuffix(base, suffix)
				}
				if !names[ref] && !names[base] {
					t.Fatalf("%s: %s is not a registered platform metric", r.Alert, ref)
				}
				covered[base] = true
			}
		}
	}
	// The four OPS-04 alert classes each have a rule.
	for _, required := range []string{
		"semaphore_controller_lease_lost_total", "semaphore_agent_lease_lost_total", // authority loss
		"semaphore_controller_oldest_terminating_seconds",                                    // stalled teardown
		"semaphore_gateway_admissions_total", "semaphore_agent_replica_start_failures_total", // failure spikes
		"semaphore_controller_unsettled_sessions", "semaphore_controller_usage_mismatched_sessions", // settlement drift
	} {
		if !covered[required] {
			t.Fatalf("no alert rule uses %s", required)
		}
	}
	if !slices.Contains(sortedKeys(names), "semaphore_gateway_admissions_total") {
		t.Fatal("metric name recorder found nothing")
	}
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

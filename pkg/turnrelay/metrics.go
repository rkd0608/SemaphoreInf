package turnrelay

import (
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// relayTotals are relay-wide running counts. Sessions add to them alongside their own
// counters, so the totals outlive a pruned session (OPS-04, ADR-066).
type relayTotals struct {
	assigned, revoked                                  atomic.Int64
	invalidGrant, closed, exists, noPorts, startFailed atomic.Int64
	bytesToWorker, bytesFromWorker, dropped            atomic.Int64
	observeMu                                          sync.Mutex
	observeFirst                                       func(time.Duration)
}

func (t *relayTotals) firstWorkerDatagram(d time.Duration) {
	t.observeMu.Lock()
	observe := t.observeFirst
	t.observeMu.Unlock()
	if observe != nil {
		observe(d)
	}
}

// liveCounts reports sessions not yet revoked and listener ports held.
func (r *Relay) liveCounts() (sessions, ports, capacity int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range r.sessions {
		if !s.isClosed() {
			sessions++
		}
	}
	return sessions, len(r.ports), r.cfg.PortMax - r.cfg.PortMin + 1
}

var (
	relaySessionsDesc = prometheus.NewDesc("semaphore_relay_sessions", "Session relays assigned and not yet revoked.", nil, nil)
	relayPortsDesc    = prometheus.NewDesc("semaphore_relay_ports_in_use", "Listener ports held by session relays.", nil, nil)
	relayCapacityDesc = prometheus.NewDesc("semaphore_relay_port_capacity", "Listener ports in the configured range (the bound on concurrent relays).", nil, nil)
	relayAssignedDesc = prometheus.NewDesc("semaphore_relay_assigned_total", "Session relays assigned.", nil, nil)
	relayRevokedDesc  = prometheus.NewDesc("semaphore_relay_revoked_total", "Session relays revoked with closure confirmed.", nil, nil)
	relayFailuresDesc = prometheus.NewDesc("semaphore_relay_assign_failures_total", "Refused relay assignments by fixed reason.", []string{"reason"}, nil)
	relayBytesDesc    = prometheus.NewDesc("semaphore_relay_peer_bytes_total", "Bytes relayed between clients and workers, by direction.", []string{"direction"}, nil)
	relayDroppedDesc  = prometheus.NewDesc("semaphore_relay_dropped_datagrams_total", "Datagrams and permissions refused for addresses outside a session's grant.", nil, nil)
	relayDescs        = []*prometheus.Desc{relaySessionsDesc, relayPortsDesc, relayCapacityDesc, relayAssignedDesc, relayRevokedDesc, relayFailuresDesc, relayBytesDesc, relayDroppedDesc}
)

type relayCollector struct{ r *Relay }

func (c relayCollector) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range relayDescs {
		ch <- d
	}
}

func (c relayCollector) Collect(ch chan<- prometheus.Metric) {
	t := c.r.totals
	sessions, ports, capacity := c.r.liveCounts()
	gauge := func(d *prometheus.Desc, v float64, labels ...string) {
		ch <- prometheus.MustNewConstMetric(d, prometheus.GaugeValue, v, labels...)
	}
	counter := func(d *prometheus.Desc, v int64, labels ...string) {
		ch <- prometheus.MustNewConstMetric(d, prometheus.CounterValue, float64(v), labels...)
	}
	gauge(relaySessionsDesc, float64(sessions))
	gauge(relayPortsDesc, float64(ports))
	gauge(relayCapacityDesc, float64(capacity))
	counter(relayAssignedDesc, t.assigned.Load())
	counter(relayRevokedDesc, t.revoked.Load())
	for reason, v := range map[string]int64{
		"invalid_grant": t.invalidGrant.Load(), "closed": t.closed.Load(), "exists": t.exists.Load(),
		"no_ports": t.noPorts.Load(), "start_failed": t.startFailed.Load(),
	} {
		counter(relayFailuresDesc, v, reason)
	}
	counter(relayBytesDesc, t.bytesToWorker.Load(), "to_worker")
	counter(relayBytesDesc, t.bytesFromWorker.Load(), "from_worker")
	counter(relayDroppedDesc, t.dropped.Load())
}

// RegisterMetrics exposes r's relay metrics on reg: live gauges and running totals read at
// scrape time, and the time from assignment to each session's first datagram from its worker.
func RegisterMetrics(reg prometheus.Registerer, r *Relay) error {
	first := prometheus.NewHistogram(prometheus.HistogramOpts{
		Name:    "semaphore_relay_first_worker_datagram_seconds",
		Help:    "Time from a relay's assignment to the first datagram relayed from its worker.",
		Buckets: []float64{.05, .1, .25, .5, 1, 2.5, 5, 10, 30, 60},
	})
	for _, c := range []prometheus.Collector{relayCollector{r: r}, first} {
		if err := reg.Register(c); err != nil {
			return fmt.Errorf("relay metrics: %w", err)
		}
	}
	r.totals.observeMu.Lock()
	r.totals.observeFirst = func(d time.Duration) { first.Observe(d.Seconds()) }
	r.totals.observeMu.Unlock()
	return nil
}

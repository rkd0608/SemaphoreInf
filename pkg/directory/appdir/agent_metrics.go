package appdir

import (
	"fmt"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// AgentMetrics instruments a worker agent (OPS-04 slice 3, ADR-066): replica start and
// recycle outcomes, startup failures by fixed phase and reason, and its lease. Labels carry
// fixed codes only. A nil *AgentMetrics records nothing.
type AgentMetrics struct {
	starts        *prometheus.CounterVec
	startFailures *prometheus.CounterVec
	recycles      *prometheus.CounterVec
	renewFailures prometheus.Counter
	leaseLosses   prometheus.Counter
}

var startupPhases = map[appcontrol.StartupPhase]bool{
	appcontrol.StartupSpec: true, appcontrol.StartupPull: true, appcontrol.StartupConfigure: true,
	appcontrol.StartupArtifacts: true, appcontrol.StartupSecrets: true, appcontrol.StartupCreate: true,
	appcontrol.StartupImage: true, appcontrol.StartupMount: true, appcontrol.StartupApplication: true, appcontrol.StartupWarmup: true,
}

func startupPhaseLabel(phase appcontrol.StartupPhase) string {
	if startupPhases[phase] {
		return string(phase)
	}
	return "other"
}

// NewAgentMetrics registers the agent metrics on reg.
func NewAgentMetrics(reg prometheus.Registerer) (*AgentMetrics, error) {
	m := &AgentMetrics{
		starts: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "semaphore_agent_replica_starts_total",
			Help: "Replica starts on this worker by outcome: ready, failed, transition_failed.",
		}, []string{"outcome"}),
		startFailures: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "semaphore_agent_replica_start_failures_total",
			Help: "Failed replica starts by the startup phase reached and a fixed reason.",
		}, []string{"phase", "reason"}),
		recycles: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "semaphore_agent_recycles_total",
			Help: "Replica recycles between sessions by outcome: ready or failed.",
		}, []string{"outcome"}),
		renewFailures: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "semaphore_agent_lease_renew_failures_total",
			Help: "Lease renewals that failed and were retried within the lease.",
		}),
		leaseLosses: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "semaphore_agent_lease_lost_total",
			Help: "Times this agent was fenced or its lease expired, ending everything it owned.",
		}),
	}
	for _, c := range []prometheus.Collector{m.starts, m.startFailures, m.recycles, m.renewFailures, m.leaseLosses} {
		if err := reg.Register(c); err != nil {
			return nil, fmt.Errorf("agent metrics: %w", err)
		}
	}
	return m, nil
}

// startFinished records one replica start: startErr is the start itself, transitionErr the
// directory's refusal to mark a started replica ready.
func (m *AgentMetrics) startFinished(startErr, transitionErr error, phase appcontrol.StartupPhase, checkpointFailed bool) {
	if m == nil {
		return
	}
	switch {
	case startErr != nil:
		m.starts.WithLabelValues("failed").Inc()
		m.startFailures.WithLabelValues(startupPhaseLabel(phase), startupFailureReason(startErr, checkpointFailed)).Inc()
	case transitionErr != nil:
		m.starts.WithLabelValues("transition_failed").Inc()
	default:
		m.starts.WithLabelValues("ready").Inc()
	}
}

func (m *AgentMetrics) recycleFinished(err error) {
	if m == nil {
		return
	}
	outcome := "ready"
	if err != nil {
		outcome = "failed"
	}
	m.recycles.WithLabelValues(outcome).Inc()
}

func (m *AgentMetrics) renewFailed() {
	if m == nil {
		return
	}
	m.renewFailures.Inc()
}

func (m *AgentMetrics) leaseLost() {
	if m == nil {
		return
	}
	m.leaseLosses.Inc()
}

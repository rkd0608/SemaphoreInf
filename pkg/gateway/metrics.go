package gateway

import (
	"sync/atomic"
)

// Metric names as they must appear when counters reach a later collector. Metric identifiers
// are part of the merge-gate contract: `stale_epoch_elected` is normative (plan 06 §4 says
// page-worthy >0) and plans F19/I1/I2 + CH-17 evidence around it. Per session 02 §14:
// counters stay session-label-free forever.
const (
	// MetricStaleEpochElected counts frames inertly dropped for carrying a stale lease_epoch
	// (F19 two-gateway misroute; I2 late writers; CH-17). NEVER surfaces an error to the client
	// stream — the count is the whole story.
	MetricStaleEpochElected = "stale_epoch_elected"
	// MetricDropHeartbeat counts heartbeat-class frames dropped under pressure (drop order
	// plan 02 §11: heartbeat < best-effort deltas < control-ack).
	MetricDropHeartbeat = "gateway_drop_total{class=heartbeat}"
	// MetricDropDelta counts best-effort content-delta frames dropped under pressure.
	MetricDropDelta = "gateway_drop_total{class=delta}"
	// MetricDropControlAck counts control-ack-class frames dropped — page-worthy if it ever
	// moves (playback.ack drives the ledger, ADR-011).
	MetricDropControlAck = "gateway_drop_total{class=control_ack}"
	// MetricEgressNoSink counts runner frames relayed while no client is attached (not in the
	// fault-table; local observability choice, recorded in JOURNAL.md).
	MetricEgressNoSink = "gateway_egress_no_sink_total"
	// MetricMeshDrop counts mesh frames dropped by the sealed in-memory link (dev shape only).
	MetricMeshDrop = "gateway_mesh_drop_total"
	// MetricMalformedJSON counts client frames that refused to parse (fail fast with reason,
	// plan 06 §1.5; connection gets a close code, the stream never lies).
	MetricMalformedJSON = "gateway_malformed_json_total"
	// MetricEpochAdopted counts frames carrying a FORWARD epoch — adopted monotonically (I2)
	// so a relay race can never counterfeit freshness backwards.
	MetricEpochAdopted = "gateway_epoch_adopted_total"
)

// Metrics is the gateway's counter bank: plain atomics, no collector dependency, no global
// mutable state (one instance per Hub — plan 08 §3 hygiene rules).
type Metrics struct {
	staleEpochElected atomic.Uint64
	dropHeartbeat     atomic.Uint64
	dropDelta         atomic.Uint64
	dropControlAck    atomic.Uint64
	egressNoSink      atomic.Uint64
	meshDrop          atomic.Uint64
	malformedJSON     atomic.Uint64
	epochAdopted      atomic.Uint64
}

// StaleEpochElected implements the F19/CH-17 counter (exact plan 06 §4 name: stale_epoch_elected).
func (m *Metrics) StaleEpochElected() uint64 { return m.staleEpochElected.Load() }
func (m *Metrics) DropHeartbeat() uint64     { return m.dropHeartbeat.Load() }
func (m *Metrics) DropDelta() uint64         { return m.dropDelta.Load() }
func (m *Metrics) DropControlAck() uint64    { return m.dropControlAck.Load() }
func (m *Metrics) EgressNoSink() uint64      { return m.egressNoSink.Load() }
func (m *Metrics) MeshDrop() uint64          { return m.meshDrop.Load() }
func (m *Metrics) MalformedJSON() uint64     { return m.malformedJSON.Load() }
func (m *Metrics) EpochAdopted() uint64      { return m.epochAdopted.Load() }

// Snapshot returns `{metric key → value}` for logs/tests (keys are the Metric* constants so a
// rename can never desynchronize evidence).
func (m *Metrics) Snapshot() map[string]uint64 {
	return map[string]uint64{
		MetricStaleEpochElected: m.staleEpochElected.Load(),
		MetricDropHeartbeat:     m.dropHeartbeat.Load(),
		MetricDropDelta:         m.dropDelta.Load(),
		MetricDropControlAck:    m.dropControlAck.Load(),
		MetricEgressNoSink:      m.egressNoSink.Load(),
		MetricMeshDrop:          m.meshDrop.Load(),
		MetricMalformedJSON:     m.malformedJSON.Load(),
		MetricEpochAdopted:      m.epochAdopted.Load(),
	}
}

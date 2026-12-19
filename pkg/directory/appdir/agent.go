package appdir

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/appsecret"
	"github.com/semaphoreinf/platform/pkg/appspec"
)

// AgentDirectory is everything an agent needs from the authority (ADR-060): the local Store,
// or the control plane's authenticated agent API for agents on other machines.
type AgentDirectory interface {
	Join(ctx context.Context, kind, id, address string, ttl time.Duration) (Member, error)
	Renew(ctx context.Context, m Member) error
	Leave(ctx context.Context, m Member) error
	Replicas(ctx context.Context, m Member) ([]Replica, error)
	ClaimSlot(ctx context.Context, m Member, claim SlotClaim) (AppRecord, Replica, bool, error)
	Transition(ctx context.Context, m Member, replicaID, from, to string) error
	PutLogs(ctx context.Context, m Member, replicaID, tail string) error
}

// RetirementDirectory keeps a slot reserved until process stop is confirmed.
type RetirementDirectory interface {
	BeginRetirement(context.Context, Member, string) error
	ConfirmStopped(context.Context, Member, []string) error
	ConfirmReaped(context.Context, Member) error
}

// StartupReporter persists startup phases and terminal reports for an owned starting replica.
type StartupReporter interface {
	RecordStartupPhase(context.Context, Member, string, appcontrol.StartupPhase) error
	RecordStartupFailure(context.Context, Member, string, StartupFailureWrite) error
}

// SlotClaim asks for one replica on a slot. The directory builds the row from the registry spec:
// endpoint http://Host:Port+spec.path (Port 0 means the spec's own port), capacity and policy.
type SlotClaim struct {
	Slot      Slot   `json:"slot"`
	ReplicaID string `json:"replica_id"`
	Host      string `json:"host"`
	Port      int    `json:"port"`
	// ICEPort is the worker UDP port published for a WebRTC app ICE on Host, or 0.
	ICEPort int `json:"ice_port,omitempty"`
}

// ClaimSlot implements AgentDirectory for the local store.
func (s *Store) ClaimSlot(ctx context.Context, m Member, claim SlotClaim) (AppRecord, Replica, bool, error) {
	return s.ClaimReplica(ctx, m, claim.Slot, func(rec AppRecord) (Replica, bool, error) {
		spec, err := appspec.Parse(rec.Spec)
		if err != nil {
			return Replica{}, false, err
		}
		port := claim.Port
		if port == 0 {
			port = spec.Port
		}
		if claim.ReplicaID == "" || claim.Host == "" || port < 1 || port > 65535 {
			return Replica{}, false, errors.New("appdir: invalid slot claim")
		}
		u := url.URL{Scheme: "http", Host: net.JoinHostPort(claim.Host, strconv.Itoa(port)), Path: spec.Path}
		endpoint := u.String()
		// An allocated agent behind a provider tunnel uses the address its provider assigned.
		var assigned string
		if err := s.pool.QueryRow(ctx, `SELECT endpoint FROM app_allocations WHERE allocation_id=$1`, m.ID).Scan(&assigned); err == nil && assigned != "" {
			base, err := url.Parse(assigned)
			if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Host == "" {
				return Replica{}, false, errors.New("appdir: invalid provider-assigned endpoint")
			}
			base.Path = spec.Path
			endpoint = base.String()
		}
		replica := Replica{ID: claim.ReplicaID, Endpoint: endpoint, Capacity: spec.Capacity(), ICEAddress: replicaICEAddress(spec, endpoint, claim.ICEPort)}
		return replica, spec.RestartAfterSession(), nil
	})
}

// AgentConfig describes one host: its slots (fixed port plus GPU set each) and how to build,
// pull, reap and read logs. Which app a slot runs comes from the registry (ADR-058).
type AgentConfig struct {
	Directory   AgentDirectory
	ID, Address string
	TTL, Tick   time.Duration
	// OutageGrace keeps the worker's replicas serving while renewal cannot reach the directory
	// (a database failover), up to this long past the last renewal; a fenced renewal still
	// stops them at once. Zero keeps the old rule (the lease alone). The directory sweeps with
	// the same grace (SEMA_GATEWAY_DB_OUTAGE_GRACE).
	OutageGrace time.Duration
	Slots       []Slot
	// Serving, when set, is the worker ingress's local serving set (ADR-117); the agent keeps
	// it in step with its own transitions and reconciles.
	Serving *ServingSet
	// SlotPort is the published port of a slot; 0 means the spec's own port (contained mode).
	SlotPort func(slot int) int
	// SlotICEPort is the worker UDP port published for the WebRTC ICE of a slot; nil or 0: none.
	SlotICEPort func(slot int) int
	// Pull fetches the image first (private registries); nil means the runtime pulls on create.
	Pull func(ctx context.Context, rec AppRecord, spec appspec.Spec) error
	// NewReplica builds an unstarted, ownership-labelled replica of spec on slot.
	NewReplica func(ctx context.Context, slot int, spec appspec.Spec) (appcontrol.ManagedReplica, error)
	// NewExactReplica builds replicas that verify the resolved image before start.
	NewExactReplica func(ctx context.Context, slot int, organization string, spec appspec.Spec, image appspec.ResolvedImage, secrets appsecret.RuntimeSecretLoader) (appcontrol.ManagedReplica, error)
	// LoadRuntimeSecrets is installed only by the trusted local rollout worker.
	LoadRuntimeSecrets func(context.Context, Member, string) ([]appsecret.RuntimeSecret, error)
	// Reap removes every allocation an earlier incarnation of this agent may have left.
	Reap func(ctx context.Context) (int, error)
	// Logs returns a replica's recent output; nil disables log shipping.
	Logs func(ctx context.Context, replica appcontrol.ManagedReplica) (string, error)
	// Follow streams a replica's output line by line (ADR-103); nil, or a directory without
	// LogBatchDirectory, turns following off.
	Follow FollowFunc
	// SampleGPUs reads the host's devices (ADR-107); nil, or a directory without
	// GPUSampleDirectory, turns GPU sampling off.
	SampleGPUs SampleGPUFunc
	Logger     *slog.Logger
	// StartupCaptureDelay is how long a replica stays ready before a cache miss is captured
	// (ADR-153); zero means one minute.
	StartupCaptureDelay time.Duration
	// Metrics, when set, records start, recycle and lease outcomes (OPS-04).
	Metrics *AgentMetrics
}

type agentSlot struct {
	id             string
	replica        appcontrol.ManagedReplica
	startupFailure *StartupFailureWrite
	busy           bool
}

type agentRun struct {
	cfg        AgentConfig
	member     Member
	retirement RetirementDirectory
	startup    StartupReporter
	mu         sync.Mutex
	slots      []agentSlot
	serial     int
	ops        sync.WaitGroup
}

// RunAgent joins with a new epoch (fencing the previous incarnation's rows), reaps orphans,
// then fills free slots from the registry, recycles drained replicas, retires stale ones and
// ships log tails, until ctx ends or it is fenced.
func RunAgent(ctx context.Context, cfg AgentConfig) error {
	if cfg.Directory == nil || cfg.NewReplica == nil || cfg.SlotPort == nil || cfg.Reap == nil || len(cfg.Slots) == 0 || cfg.TTL <= 0 {
		return errors.New("appdir agent: invalid config")
	}
	if cfg.Tick <= 0 {
		cfg.Tick = cfg.TTL / 4
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	member, err := cfg.Directory.Join(ctx, KindAgent, cfg.ID, cfg.Address, cfg.TTL)
	if err != nil {
		return fmt.Errorf("%w: join: %w", ErrUnavailable, err)
	}
	reaped, err := cfg.Reap(ctx)
	if err != nil {
		return fmt.Errorf("%w: orphan reap must succeed before allocation: %w", ErrUnavailable, err)
	}
	retirement, _ := cfg.Directory.(RetirementDirectory)
	if retirement != nil {
		if err := retirement.ConfirmReaped(ctx, member); err != nil {
			return fmt.Errorf("confirm local orphan cleanup: %w", err)
		}
	}
	cfg.Logger.Info("agent joined", "agent", cfg.ID, "epoch", member.Epoch, "orphans_reaped", reaped)
	startup, _ := cfg.Directory.(StartupReporter)
	run := &agentRun{cfg: cfg, member: member, retirement: retirement, startup: startup, slots: make([]agentSlot, len(cfg.Slots))}
	inner, fence := context.WithCancelCause(ctx)
	defer fence(nil)
	go keepLease(inner, cfg.Directory, member, cfg.OutageGrace, fence, cfg.Logger, cfg.Metrics)
	// Output shipping has its own loop: a slow or stuck log read never delays starts,
	// recycles or retirements (OPS-03, ADR-067).
	var shipping sync.WaitGroup
	if cfg.Logs != nil {
		shipping.Add(1)
		go func() {
			defer shipping.Done()
			run.shipLoop(inner, 8*cfg.Tick)
		}()
	}
	if batches, ok := cfg.Directory.(LogBatchDirectory); ok && cfg.Follow != nil {
		shipping.Add(1)
		go func() {
			defer shipping.Done()
			run.followLoop(inner, newOutputFollowers(batches, member, cfg.Follow, cfg.Logger), cfg.Tick)
		}()
	}
	if gpus, ok := cfg.Directory.(GPUSampleDirectory); ok && cfg.SampleGPUs != nil {
		shipping.Add(1)
		go func() {
			defer shipping.Done()
			runGPUSampler(inner, gpus, member, cfg.SampleGPUs, defaultGPUTiming, cfg.Logger)
		}()
	}
	ticker := time.NewTicker(cfg.Tick)
	defer ticker.Stop()
	for {
		run.reconcile(inner)
		select {
		case <-inner.Done():
			shipping.Wait()
			return run.shutdown(ctx, context.Cause(inner))
		case <-ticker.C:
		}
	}
}

// shipLoop ships output tails every interval until ctx ends.
func (a *agentRun) shipLoop(ctx context.Context, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.shipLogs(ctx)
		}
	}
}

// keepLease renews every TTL/3. Transient failures are retried until the lease deadline; past
// it, or on ErrFenced, the member fences itself, because the directory may already have ended
// everything it owned.
func keepLease(ctx context.Context, store AgentDirectory, m Member, grace time.Duration, fence context.CancelCauseFunc, log *slog.Logger, metrics *AgentMetrics) {
	ticker := time.NewTicker(m.TTL / 3)
	defer ticker.Stop()
	lastOK := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		call, cancel := context.WithTimeout(ctx, m.TTL/3)
		err := store.Renew(call, m)
		cancel()
		if err == nil {
			lastOK = time.Now()
			continue
		}
		if lost, _ := renewalVerdict(err, time.Since(lastOK), m.TTL, grace); lost {
			log.Error("lease lost; self-fencing", "member", m.ID, "epoch", m.Epoch, "error", err)
			metrics.leaseLost()
			fence(ErrFenced)
			return
		}
		metrics.renewFailed()
		log.Warn("lease renewal failed; replicas keep serving within the outage grace", "member", m.ID, "error", err)
	}
}

func (a *agentRun) reconcile(ctx context.Context) {
	// A local agent sweeps; remote agents leave sweeping to the control plane (ADR-060).
	if sweeper, ok := a.cfg.Directory.(interface {
		Sweep(context.Context) (SweepResult, error)
	}); ok {
		if _, err := sweeper.Sweep(ctx); err != nil && ctx.Err() == nil {
			a.cfg.Logger.Warn("sweep failed", "error", err)
		}
	}
	read := a.servingBegin()
	rows, err := a.cfg.Directory.Replicas(ctx, a.member)
	if err != nil {
		return
	}
	if a.cfg.Serving != nil {
		a.cfg.Serving.Replace(read, rows)
	}
	byID := map[string]Replica{}
	for _, r := range rows {
		byID[r.ID] = r
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for i := range a.slots {
		s := &a.slots[i]
		if s.busy || ctx.Err() != nil {
			continue
		}
		row, known := byID[s.id]
		var op func(context.Context, int, Replica)
		switch {
		case s.id == "":
			op = a.fillSlot
		case !known:
			continue
		case row.State == StateStarting && s.startupFailure != nil:
			op = a.persistStartupFailure
		case a.retirement != nil && (row.State == StateRetiring || row.State == StateFailed || row.State == StateLost || row.State == StateRemoved):
			op = a.finishLocalRetirement
		case a.retirement != nil && !row.Current && row.Held == 0:
			op = a.retireSlot
		case row.State == StateFailed || row.State == StateLost:
			op = a.clearSlot
		case !row.Current && row.Held == 0 && (row.State == StateReady || row.State == StateDraining):
			op = a.retireSlot
		case row.State == StateReady && s.replica != nil && !s.replica.Ready():
			a.withdraw(s.id)
			_ = a.cfg.Directory.Transition(ctx, a.member, s.id, StateReady, StateFailed)
		case row.State == StateDraining && row.Held == 0:
			op = a.recycleSlot
		}
		if op != nil {
			s.busy = true
			a.ops.Add(1)
			go func(i int, row Replica) { defer a.ops.Done(); op(ctx, i, row); a.done(i) }(i, row)
		}
	}
}

func (a *agentRun) slotClaim(i int, id string) SlotClaim {
	claim := SlotClaim{Slot: a.cfg.Slots[i], ReplicaID: id, Host: a.cfg.Address, Port: a.cfg.SlotPort(i)}
	if a.cfg.SlotICEPort != nil {
		claim.ICEPort = a.cfg.SlotICEPort(i)
	}
	return claim
}

func (a *agentRun) done(i int) { a.mu.Lock(); a.slots[i].busy = false; a.mu.Unlock() }

// withdraw takes a replica out of the ingress serving set before it leaves ready (ADR-117
// rule 2).
func (a *agentRun) withdraw(id string) {
	if a.cfg.Serving != nil {
		a.cfg.Serving.Withdraw(id)
	}
}

func (a *agentRun) servingBegin() uint64 {
	if a.cfg.Serving == nil {
		return 0
	}
	return a.cfg.Serving.Begin()
}

// refreshServing re-reads the agent's rows right after a transition to ready, so the new
// replica or generation serves at once instead of on the next tick. The generation comes from
// the directory, never from local arithmetic.
func (a *agentRun) refreshServing(ctx context.Context) {
	if a.cfg.Serving == nil {
		return
	}
	read := a.cfg.Serving.Begin()
	rows, err := a.cfg.Directory.Replicas(ctx, a.member)
	if err != nil {
		return // fails closed: the next reconcile adds it
	}
	a.cfg.Serving.Replace(read, rows)
}

// fillSlot claims a replica from the registry for an empty slot, then starts it.
func (a *agentRun) fillSlot(ctx context.Context, i int, _ Replica) {
	a.mu.Lock()
	a.serial++
	id := fmt.Sprintf("%s-e%d-r%d", a.cfg.ID, a.member.Epoch, a.serial)
	a.mu.Unlock()
	rec, row, ok, err := a.cfg.Directory.ClaimSlot(ctx, a.member, a.slotClaim(i, id))
	if err != nil || !ok {
		if err != nil && ctx.Err() == nil {
			a.cfg.Logger.Warn("replica claim failed", "slot", i, "error", err)
		}
		return
	}
	a.mu.Lock()
	a.slots[i].id = row.ID
	a.mu.Unlock()
	phase := appcontrol.StartupSpec
	checkpointFailed := false
	checkpoint := func(ctx context.Context, next appcontrol.StartupPhase) error {
		phase = next
		if a.startup == nil {
			return nil
		}
		err := a.startup.RecordStartupPhase(ctx, a.member, row.ID, next)
		checkpointFailed = err != nil
		return err
	}
	spec, err := appspec.Parse(rec.Spec)
	start, pull := ctx, ctx
	if err == nil {
		// One budget covers the whole start unless the spec splits it (ADR-153): then the
		// image has its own budget and the app's starts when the container starts.
		budgets := spec.StartupBudgets()
		var cancel context.CancelFunc
		start, cancel = context.WithTimeout(ctx, budgets.Overall)
		defer cancel()
		pull = start
		if budgets.Split {
			var cancelPull context.CancelFunc
			pull, cancelPull = context.WithTimeout(start, budgets.Image)
			defer cancelPull()
		}
	}
	var replica appcontrol.ManagedReplica
	if err == nil && rec.ResolvedImage != nil && a.cfg.NewExactReplica == nil {
		phase = appcontrol.StartupConfigure
		err = errors.New("agent: exact image verification is unavailable")
	}
	if err == nil && a.cfg.Pull != nil {
		if err = checkpoint(start, appcontrol.StartupPull); err == nil {
			err = a.cfg.Pull(pull, rec, spec)
		}
	}
	if err == nil {
		err = checkpoint(start, appcontrol.StartupConfigure)
	}
	if err == nil {
		if rec.ResolvedImage != nil {
			var secrets appsecret.RuntimeSecretLoader
			if rec.RuntimeSecrets && a.cfg.LoadRuntimeSecrets == nil {
				err = errors.New("agent: local runtime secret delivery is unavailable")
			} else {
				if rec.RuntimeSecrets {
					secrets = func(ctx context.Context) ([]appsecret.RuntimeSecret, error) {
						return a.cfg.LoadRuntimeSecrets(ctx, a.member, row.ID)
					}
				}
				replica, err = a.cfg.NewExactReplica(WithStartingReplica(start, a.member, row.ID), i, rec.TenantID, spec, *rec.ResolvedImage, secrets)
			}
		} else {
			replica, err = a.cfg.NewReplica(WithStartingReplica(start, a.member, row.ID), i, spec)
		}
	}
	a.mu.Lock()
	a.slots[i].replica = replica
	a.mu.Unlock()
	if err == nil {
		if observed, ok := replica.(interface {
			StartObserved(context.Context, appcontrol.StartupObserver) error
		}); ok && a.startup != nil {
			err = observed.StartObserved(start, checkpoint)
		} else if err = checkpoint(start, appcontrol.StartupApplication); err == nil {
			err = replica.Start(start)
		}
		if err == nil && !replica.Ready() {
			err = errors.New("start returned without readiness")
		}
	}
	if err == nil && rec.ResolvedImage != nil {
		err = a.reportRunningImage(ctx, row.ID, replica, true)
	}
	if err == nil {
		err = a.cfg.Directory.Transition(ctx, a.member, row.ID, StateStarting, StateReady)
		a.cfg.Metrics.startFinished(nil, err, phase, false)
		if err == nil {
			a.refreshServing(ctx)
			a.scheduleStartupCapture(ctx, i, replica)
		}
	} else if a.startup != nil {
		a.cfg.Metrics.startFinished(err, nil, phase, checkpointFailed)
		report := StartupFailureWrite{Phase: phase, Reason: startupFailureReason(err, checkpointFailed)}
		if phase == appcontrol.StartupApplication && replica != nil && a.cfg.Logs != nil {
			call, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			if tail, logErr := a.cfg.Logs(call, replica); logErr == nil {
				report.Tail = boundedReplicaLog(tail)
			} else {
				a.cfg.Logger.Warn("startup failure output unavailable", "replica", row.ID, "error", logErr)
			}
			cancel()
		}
		a.mu.Lock()
		a.slots[i].startupFailure = &report
		a.mu.Unlock()
		a.persistStartupFailure(ctx, i, row)
	} else {
		a.cfg.Metrics.startFinished(err, nil, phase, checkpointFailed)
		_ = a.cfg.Directory.Transition(ctx, a.member, row.ID, StateStarting, StateFailed)
	}
	a.cfg.Logger.Info("replica started", "replica", row.ID, "app", rec.App, "version", rec.Version, "endpoint", row.Endpoint, "error", err)
}

func startupFailureReason(err error, checkpointFailed bool) string {
	switch {
	case checkpointFailed:
		return "checkpoint_failed"
	case errors.Is(err, appcontrol.ErrStartupProcessExited):
		return "process_exited"
	case errors.Is(err, appcontrol.ErrStartupHealthTimeout), errors.Is(err, context.DeadlineExceeded):
		return "startup_timeout"
	case errors.Is(err, context.Canceled):
		return "startup_cancelled"
	default:
		return "phase_failed"
	}
}

func (a *agentRun) persistStartupFailure(ctx context.Context, i int, row Replica) {
	a.mu.Lock()
	report := *a.slots[i].startupFailure
	a.mu.Unlock()
	call, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := a.startup.RecordStartupFailure(call, a.member, row.ID, report); err != nil {
		a.cfg.Logger.Warn("startup report write failed", "replica", row.ID, "error", err)
		return
	}
	a.mu.Lock()
	a.slots[i].startupFailure = nil
	a.mu.Unlock()
}

func (a *agentRun) recycleSlot(ctx context.Context, i int, row Replica) {
	a.mu.Lock()
	id, replica := a.slots[i].id, a.slots[i].replica
	a.mu.Unlock()
	a.withdraw(id)
	if err := a.cfg.Directory.Transition(ctx, a.member, id, StateDraining, StateRecycling); err != nil {
		return
	}
	err := a.restartTimed(ctx, id, replica)
	a.reportReleaseEvidence(ctx, id, row.Generation, replica)
	if err == nil {
		err = a.reportRunningImage(ctx, id, replica, false)
	}
	a.cfg.Metrics.recycleFinished(err)
	if err == nil {
		err = a.cfg.Directory.Transition(ctx, a.member, id, StateRecycling, StateReady)
		if err == nil && a.cfg.Serving != nil {
			a.cfg.Serving.Readmit(id)
			a.refreshServing(ctx)
		}
	} else if reporter, ok := a.cfg.Directory.(RecycleFailureReporter); ok {
		// The report ends the replica as failed together with its reason and output (ADR-067).
		report := RecycleFailureWrite{Reason: recycleFailureReason(err)}
		if a.cfg.Logs != nil {
			call, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			if tail, logErr := a.cfg.Logs(call, replica); logErr == nil {
				report.Tail = boundedReplicaLog(tail)
			}
			cancel()
		}
		if reportErr := reporter.RecordRecycleFailure(ctx, a.member, id, report); reportErr != nil {
			a.cfg.Logger.Warn("recycle failure report failed", "replica", id, "error", reportErr)
			_ = a.cfg.Directory.Transition(ctx, a.member, id, StateRecycling, StateFailed)
		}
	} else {
		_ = a.cfg.Directory.Transition(ctx, a.member, id, StateRecycling, StateFailed)
	}
	a.cfg.Logger.Info("replica recycled", "replica", id, "error", err)
}

// ReleaseEvidenceReporter persists device-release diagnostics for the current recycle.
type ReleaseEvidenceReporter interface {
	RecordReleaseEvidence(context.Context, Member, string, int64, appcontrol.ReleaseEvidence) error
}

func (a *agentRun) reportReleaseEvidence(ctx context.Context, id string, generation int64, replica appcontrol.ManagedReplica) {
	reporter, reports := a.cfg.Directory.(ReleaseEvidenceReporter)
	source, hasEvidence := replica.(interface {
		ReleaseEvidence() *appcontrol.ReleaseEvidence
	})
	if !reports || !hasEvidence {
		return
	}
	evidence := source.ReleaseEvidence()
	if evidence == nil {
		return
	}
	call, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := reporter.RecordReleaseEvidence(call, a.member, id, generation, *evidence); err != nil {
		a.cfg.Logger.Warn("release evidence report failed", "replica", id, "error", err)
	}
}

// RecyclePhaseReporter times the steps of an owned recycling replica.
type RecyclePhaseReporter interface {
	RecordRecyclePhase(context.Context, Member, string, appcontrol.StartupPhase) error
}

// restartTimed restarts the replica, reporting each step when both the replica and the
// directory support it. A failed report only loses a timing; it never fails the recycle.
func (a *agentRun) restartTimed(ctx context.Context, id string, replica appcontrol.ManagedReplica) error {
	reporter, reports := a.cfg.Directory.(RecyclePhaseReporter)
	observed, observes := replica.(interface {
		RestartObserved(context.Context, appcontrol.RecycleObserver) error
	})
	if !reports || !observes {
		return replica.Restart(ctx)
	}
	return observed.RestartObserved(ctx, func(ctx context.Context, step appcontrol.StartupPhase) {
		if err := reporter.RecordRecyclePhase(ctx, a.member, id, step); err != nil {
			a.cfg.Logger.Warn("recycle step report failed", "replica", id, "step", step, "error", err)
		}
	})
}

// retireSlot removes an empty replica whose app was deleted or redeployed.
func (a *agentRun) retireSlot(ctx context.Context, i int, row Replica) {
	a.withdraw(row.ID)
	if a.retirement != nil {
		if err := a.retirement.BeginRetirement(ctx, a.member, row.ID); err == nil {
			a.finishLocalRetirement(ctx, i, row)
		}
		return
	}
	if err := a.cfg.Directory.Transition(ctx, a.member, row.ID, row.State, StateRemoved); err != nil {
		return
	}
	a.cfg.Logger.Info("replica retired", "replica", row.ID, "app", row.App)
	a.release(ctx, i)
}

func (a *agentRun) finishLocalRetirement(ctx context.Context, i int, row Replica) {
	if !a.closeSlot(ctx, i) {
		return
	}
	if err := a.retirement.ConfirmStopped(ctx, a.member, []string{row.ID}); err != nil {
		a.cfg.Logger.Error("replica stop receipt unconfirmed; slot held", "replica", row.ID, "error", err)
		return
	}
	a.freeSlot(i)
	a.cfg.Logger.Info("replica retired", "replica", row.ID, "app", row.App)
}

// clearSlot frees a failed or lost replica's slot for a fresh claim.
func (a *agentRun) clearSlot(ctx context.Context, i int, row Replica) {
	if !a.release(ctx, i) {
		return
	}
	if row.State == StateFailed {
		_ = a.cfg.Directory.Transition(ctx, a.member, row.ID, StateFailed, StateRemoved)
	}
}

// release closes the slot's container; on uncertain cleanup the slot stays held.
func (a *agentRun) release(ctx context.Context, i int) bool {
	if !a.closeSlot(ctx, i) {
		return false
	}
	a.freeSlot(i)
	return true
}

func (a *agentRun) closeSlot(ctx context.Context, i int) bool {
	a.mu.Lock()
	id, replica := a.slots[i].id, a.slots[i].replica
	a.mu.Unlock()
	a.withdraw(id)
	if replica != nil {
		if err := replica.Close(ctx); err != nil {
			a.cfg.Logger.Error("replica cleanup unconfirmed; slot held", "replica", id, "error", err)
			return false
		}
	}
	return true
}

func (a *agentRun) freeSlot(i int) {
	a.mu.Lock()
	a.slots[i].id, a.slots[i].replica, a.slots[i].startupFailure = "", nil, nil
	a.mu.Unlock()
}

// followLoop keeps one output follower per live replica until ctx ends.
func (a *agentRun) followLoop(ctx context.Context, followers *outputFollowers, tick time.Duration) {
	defer followers.stop()
	ticker := time.NewTicker(tick)
	defer ticker.Stop()
	for {
		live := map[string]appcontrol.ManagedReplica{}
		a.mu.Lock()
		for _, s := range a.slots {
			if s.id != "" && s.replica != nil {
				live[s.id] = s.replica
			}
		}
		a.mu.Unlock()
		followers.reconcile(ctx, live)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (a *agentRun) shipLogs(ctx context.Context) {
	a.mu.Lock()
	type owned struct {
		id      string
		replica appcontrol.ManagedReplica
	}
	var all []owned
	for _, s := range a.slots {
		if s.id != "" && s.replica != nil {
			all = append(all, owned{s.id, s.replica})
		}
	}
	a.mu.Unlock()
	for _, o := range all {
		call, cancel := context.WithTimeout(ctx, 5*time.Second)
		if tail, err := a.cfg.Logs(call, o.replica); err == nil {
			_ = a.cfg.Directory.PutLogs(call, a.member, o.id, tail)
		}
		cancel()
	}
}

// shutdown closes every local replica. On a clean stop the lease is released at once so a
// sweep settles anything still recorded; when fenced, the directory already owns that.
func (a *agentRun) shutdown(parent context.Context, cause error) error {
	// Fenced or stopping: serve nothing from here on, before waiting for anything (ADR-117
	// rule 4).
	if a.cfg.Serving != nil {
		a.cfg.Serving.Clear()
	}
	a.ops.Wait()
	cleanup, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var result error
	var stopped []string
	for i := range a.slots {
		slot := &a.slots[i]
		if slot.replica != nil {
			if err := slot.replica.Close(cleanup); err != nil {
				result = errors.Join(result, err)
				continue
			}
		}
		if slot.id != "" {
			stopped = append(stopped, slot.id)
		}
	}
	if !errors.Is(cause, ErrFenced) {
		if a.retirement != nil && len(stopped) > 0 {
			result = errors.Join(result, a.retirement.ConfirmStopped(cleanup, a.member, stopped))
		}
		result = errors.Join(result, a.cfg.Directory.Leave(cleanup, a.member))
	}
	if parent.Err() != nil && !errors.Is(cause, ErrFenced) {
		return result
	}
	return errors.Join(cause, result)
}

// reportRunningImage tells a directory that checks readiness against the verified image which
// image the current container runs (ADR-112). A replica that runs an exact image must name it;
// required is false for a recycle, where a replica without an exact image reports nothing.
func (a *agentRun) reportRunningImage(ctx context.Context, id string, replica appcontrol.ManagedReplica, required bool) error {
	reporter, ok := a.cfg.Directory.(RunningImageReporter)
	if !ok {
		return nil
	}
	var image string
	if named, ok := replica.(interface{ RunningImage() string }); ok {
		image = named.RunningImage()
	}
	if image == "" {
		if required {
			return errors.New("agent: replica did not report its verified image")
		}
		return nil
	}
	return reporter.RecordRunningImage(ctx, a.member, id, image)
}

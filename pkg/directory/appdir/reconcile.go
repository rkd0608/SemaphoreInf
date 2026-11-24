package appdir

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"time"
)

// Quarantine reasons recorded on a provider resource before it is cleaned up.
const (
	// QuarantineUntracked: tagged with this cluster but no ledger row names it.
	QuarantineUntracked = "untracked"
	// QuarantineDuplicate: one of several live resources for one allocation, or a second
	// resource next to the allocation's own.
	QuarantineDuplicate = "duplicate"
	// QuarantineWrongProfile: tagged for an allocation but launched from another profile.
	QuarantineWrongProfile = "wrong_profile"
	// QuarantineWrongPlacement: tagged for an allocation but observed in another account,
	// region or subnet than the intent recorded.
	QuarantineWrongPlacement = "wrong_placement"
	// QuarantinePostTerminal: still live for an allocation the ledger already settled.
	QuarantinePostTerminal = "post_terminal"
	// QuarantineLateDuplicate: a create result that arrived after another resource was adopted.
	QuarantineLateDuplicate = "late_duplicate"
)

// Observations recorded when no provider phase applies.
const (
	ObservedAbsent    = "absent"
	ObservedUncertain = "uncertain"
	// ObservedCleanupPending: the main resource is gone but an owned child still exists, so
	// the allocation keeps holding its quota.
	ObservedCleanupPending = "cleanup_pending"
)

// maxListPages bounds one listing; a provider that never finishes paging yields no conclusion.
const maxListPages = 10000

// ReconcileReport counts what one reconciliation pass changed.
type ReconcileReport struct {
	Adopted, Absent, Exited, Confirmed, Orphans, TerminateRetries int
	// Stopped counts resources the provider reports stopped or stopping outside a release.
	// They are terminated, because a stopped resource still owns its disks and interfaces.
	Stopped int
	// Uncertain counts ledger rows this pass could not settle: listing lag, an inspection
	// failure, duplicates, or a profile mismatch awaiting cleanup.
	Uncertain int
	// CleanupPending counts allocations whose main resource is gone but an owned child remains.
	CleanupPending int
}

type ledgerRow struct {
	id, state, ref, profile, placement string
	// old is true once the row is older than the absence grace period.
	old bool
	// orphan rows record a quarantined resource; its children carry another row's tag.
	orphan bool
	// createIssuedAt/createOperation record that a provider create went out and its operation
	// handle (migration 0073); a pending create shields the row from absence.
	createIssuedAt  time.Time
	createOperation string
}

// reconcilePass holds one pass's complete provider view and decisions.
type reconcilePass struct {
	a      *Allocator
	report ReconcileReport
	byTag  map[string][]ProviderResource
	byRef  map[string]ProviderResource
	// reasons are quarantine reasons decided while matching ledger rows, by provider reference.
	reasons map[string]string
}

// Reconcile compares the provider's tagged resources with the ledger (ADR-059 table, hardened
// by CORE-05a). It concludes nothing from an incomplete listing. Absence of a resource that
// once existed, or of one an ambiguous create may have made, needs the absence grace period
// and, when the provider supports it, an authoritative direct inspection. Adoption needs one
// unique live resource with the recorded launch profile; everything else live is quarantined
// with a reason and terminated. Only a terminal observation, or authoritative absence,
// confirms a release.
func (a *Allocator) Reconcile(ctx context.Context) (ReconcileReport, error) {
	listed, err := a.listAll(ctx)
	if err != nil {
		return ReconcileReport{}, fmt.Errorf("provider list: %w", err)
	}
	pass := &reconcilePass{a: a, byTag: map[string][]ProviderResource{}, byRef: map[string]ProviderResource{}, reasons: map[string]string{}}
	for _, r := range listed {
		pass.byTag[r.AllocationID] = append(pass.byTag[r.AllocationID], r)
		pass.byRef[r.Ref] = r
	}
	ledger, err := a.ledgerRows(ctx)
	if err != nil {
		return pass.report, err
	}
	states := map[string]string{}
	var result error
	for _, r := range ledger {
		states[r.id] = r.state
		switch r.state {
		case AllocIntent, AllocUnknown:
			result = errors.Join(result, pass.resolveIntent(ctx, r))
		case AllocRunning:
			result = errors.Join(result, pass.observeRunning(ctx, r))
		case AllocTerminating:
			result = errors.Join(result, pass.confirmTerminating(ctx, r))
		}
	}
	result = errors.Join(result, pass.quarantineUnowned(ctx, listed, states))
	result = errors.Join(result, a.recordInnerCleanup(ctx))
	return pass.report, errors.Join(result, a.reconcileCacheVolumes(ctx))
}

// recordInnerCleanup settles, once per terminated prepared allocation, whether its worker
// confirmed stopping every replica it ran (confirmed) or only the provider's outer
// termination was verified (unobserved).
func (a *Allocator) recordInnerCleanup(ctx context.Context) error {
	if _, ok := a.cfg.Provider.(PreparedRevisionProvider); !ok {
		return nil // only prepared providers create revision-bound worker allocations
	}
	return a.cfg.Store.inTx(ctx, a.member, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
UPDATE app_allocations x SET inner_cleanup = CASE WHEN EXISTS (
    SELECT 1 FROM app_replicas r WHERE r.agent_id=x.allocation_id AND NOT (r.state='removed' AND r.stop_confirmed))
  THEN 'unobserved' ELSE 'confirmed' END
WHERE x.cluster=$1 AND x.state='terminated' AND x.inner_cleanup='' AND x.org_revision_id IS NOT NULL AND NOT x.orphan`, a.cfg.Cluster)
		return err
	})
}

// listAll reads every page of the cluster listing, or fails without a partial result.
func (a *Allocator) listAll(ctx context.Context) ([]ProviderResource, error) {
	paged, ok := a.cfg.Provider.(PagedLister)
	if !ok {
		call, cancel := a.call(ctx)
		defer cancel()
		return a.cfg.Provider.List(call, a.cfg.Cluster)
	}
	var out []ProviderResource
	seen := map[string]bool{}
	token := ""
	for page := 1; page <= maxListPages; page++ {
		call, cancel := a.call(ctx)
		items, next, err := paged.ListPage(call, a.cfg.Cluster, token)
		cancel()
		if err != nil {
			return nil, fmt.Errorf("page %d: %w", page, err)
		}
		out = append(out, items...)
		if next == "" {
			return out, nil
		}
		if seen[next] {
			return nil, errors.New("listing repeated a page token")
		}
		seen[next], token = true, next
	}
	return nil, errors.New("listing did not finish")
}

func (a *Allocator) ledgerRows(ctx context.Context) ([]ledgerRow, error) {
	rows, err := a.cfg.Store.pool.Query(ctx, `
SELECT allocation_id, state, COALESCE(provider_ref,''), profile_id, placement,
  created_at < now() - make_interval(secs => $2::float8), orphan,
  COALESCE(create_issued_at, to_timestamp(0)), create_operation
FROM app_allocations WHERE cluster=$1`, a.cfg.Cluster, a.cfg.AbsentGrace.Seconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ledgerRow
	for rows.Next() {
		var r ledgerRow
		if err := rows.Scan(&r.id, &r.state, &r.ref, &r.profile, &r.placement, &r.old, &r.orphan,
			&r.createIssuedAt, &r.createOperation); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// createUnresolved reports whether the row's recorded create is still unresolved, in which
// case the row must not be judged absent or terminated — no matter what the listing shows:
// a pending operation can still produce a resource, and a terminal match may be a leftover
// the operation's own conclusion must reconcile first. A provider with a create-operation
// handle decides from the operation itself: pending shields the row, concluded without a
// resource makes absence eligible, concluded with one falls through to the listing/inspection
// paths below. Without a handle, a create issued inside the configured window shields the
// row; without either, the created_at-age grace applies as before.
func (p *reconcilePass) createUnresolved(ctx context.Context, r ledgerRow) (bool, error) {
	if r.createOperation != "" {
		if observer, ok := p.a.cfg.Provider.(CreateObserver); ok {
			concluded, created, err := observer.CreateConcluded(ctx, r.createOperation)
			if err != nil {
				return false, fmt.Errorf("create operation %s: %w", r.createOperation, err)
			}
			if !concluded {
				return true, nil
			}
			if !created {
				return false, nil
			}
			// The operation created the resource: adopt through the read paths as usual.
			return false, nil
		}
	}
	if !r.createIssuedAt.IsZero() && p.a.cfg.CreateWindow > 0 &&
		time.Since(r.createIssuedAt) < p.a.cfg.CreateWindow {
		return true, nil
	}
	return false, nil
}

// resolveIntent settles an intent or unknown row from what exists for its allocation tag.
func (p *reconcilePass) resolveIntent(ctx context.Context, r ledgerRow) error {
	a := p.a
	matches := p.byTag[r.id]
	if len(matches) == 0 {
		shielded, err := p.createUnresolved(ctx, r)
		if err != nil {
			return p.uncertain(ctx, r.id, fmt.Errorf("inspect allocation %s: %w", r.id, err))
		}
		if shielded {
			return p.uncertain(ctx, r.id, nil) // a create may still be in flight
		}
		if !r.old {
			return nil // a create may still be in flight or not yet listed
		}
		if inspector, ok := a.cfg.Provider.(Inspector); ok {
			call, cancel := a.call(ctx)
			found, err := inspector.InspectAllocation(call, a.cfg.Cluster, r.id)
			cancel()
			if err != nil {
				return p.uncertain(ctx, r.id, fmt.Errorf("inspect allocation %s: %w", r.id, err))
			}
			matches = found
		}
		if len(matches) == 0 {
			if a.set(ctx, r.id, []string{r.state}, AllocAbsent, "", "no resource after grace in a complete listing or direct inspection; nothing was created") == nil {
				p.report.Absent++
				return a.observe(ctx, r.id, ObservedAbsent)
			}
			return nil
		}
	}
	var live []ProviderResource
	for _, m := range matches {
		if m.ObservedPhase() != PhaseTerminal {
			live = append(live, m)
		}
	}
	switch {
	case len(live) > 1:
		// No resource is uniquely ours: adopt none and quarantine all of them.
		for _, m := range live {
			p.reasons[m.Ref] = QuarantineDuplicate
		}
		return p.uncertain(ctx, r.id, nil)
	case len(live) == 0:
		// Every match is terminal: only the operation's own conclusion reconciles that while
		// the create is unresolved (a pending op can still produce the live resource).
		shielded, err := p.createUnresolved(ctx, r)
		if err != nil {
			return p.uncertain(ctx, r.id, fmt.Errorf("inspect allocation %s: %w", r.id, err))
		}
		if shielded {
			return p.uncertain(ctx, r.id, nil)
		}
		if settled, err := p.childrenSettled(ctx, r); !settled {
			return err
		}
		if a.set(ctx, r.id, []string{r.state}, AllocTerminated, matches[0].Ref, "every resource for this allocation is terminal") == nil {
			p.report.Adopted++
			return a.observe(ctx, r.id, PhaseTerminal)
		}
		return nil
	}
	m := live[0]
	if r.profile != "" && m.Profile != r.profile {
		p.reasons[m.Ref] = QuarantineWrongProfile
		return p.uncertain(ctx, r.id, nil)
	}
	if r.placement != "" && m.Placement != r.placement {
		p.reasons[m.Ref] = QuarantineWrongPlacement
		return p.uncertain(ctx, r.id, nil)
	}
	switch m.ObservedPhase() {
	case PhasePending, PhaseRunning:
		if a.set(ctx, r.id, []string{r.state}, AllocRunning, m.Ref, "adopted from provider listing") == nil {
			p.report.Adopted++
			return a.observe(ctx, r.id, m.ObservedPhase())
		}
		return nil
	}
	// Ours but stopped: adopt it only to terminate it — but never while the row's create
	// operation is unresolved: the op can still produce the live resource this should be.
	shielded, err := p.createUnresolved(ctx, r)
	if err != nil {
		return p.uncertain(ctx, r.id, fmt.Errorf("inspect allocation %s: %w", r.id, err))
	}
	if shielded {
		return p.uncertain(ctx, r.id, nil)
	}
	if a.set(ctx, r.id, []string{r.state}, AllocTerminating, m.Ref, "adopted a "+m.ObservedPhase()+" resource; terminating it") != nil {
		return nil
	}
	p.report.Adopted++
	p.report.Stopped++
	return errors.Join(a.observe(ctx, r.id, m.ObservedPhase()), a.cfg.Store.RevokeAgentTokens(ctx, r.id), a.terminate(ctx, r.id, m.Ref))
}

// observeRunning checks a running row's own resource.
func (p *reconcilePass) observeRunning(ctx context.Context, r ledgerRow) error {
	a := p.a
	res, ok := p.byRef[r.ref]
	if !ok && r.ref != "" {
		shielded, err := p.createUnresolved(ctx, r)
		if err != nil {
			return p.uncertain(ctx, r.id, fmt.Errorf("inspect %s: %w", r.ref, err))
		}
		if shielded {
			return p.uncertain(ctx, r.id, nil) // its create operation is still unresolved
		}
		inspector, has := a.cfg.Provider.(Inspector)
		if !has {
			if a.set(ctx, r.id, []string{AllocRunning}, AllocTerminated, "", "provider no longer runs it (unexpected exit)") == nil {
				p.report.Exited++
			}
			return nil
		}
		if !r.old {
			return p.uncertain(ctx, r.id, nil) // a fresh resource may not be listed yet
		}
		call, cancel := a.call(ctx)
		inspected, found, err := inspector.InspectRef(call, r.ref)
		cancel()
		if err != nil {
			return p.uncertain(ctx, r.id, fmt.Errorf("inspect %s: %w", r.ref, err))
		}
		if !found {
			return p.exited(ctx, r, ObservedAbsent, "provider has no such resource (unexpected exit)")
		}
		res = inspected
	}
	phase := res.ObservedPhase()
	switch phase {
	case PhasePending, PhaseRunning:
		return a.observe(ctx, r.id, phase)
	case PhaseTerminal:
		// Only the operation's own conclusion settles the row against a terminal resource
		// while its create is unresolved: the op can still produce the live one.
		shielded, err := p.createUnresolved(ctx, r)
		if err != nil {
			return p.uncertain(ctx, r.id, fmt.Errorf("inspect %s: %w", r.ref, err))
		}
		if shielded {
			return p.uncertain(ctx, r.id, nil)
		}
		return p.exited(ctx, r, phase, "provider no longer runs it (unexpected exit)")
	}
	// Stopped or stopping outside a release: it still owns its disks and interfaces.
	shielded, err := p.createUnresolved(ctx, r)
	if err != nil {
		return p.uncertain(ctx, r.id, fmt.Errorf("inspect %s: %w", r.ref, err))
	}
	if shielded {
		return p.uncertain(ctx, r.id, nil)
	}
	if a.set(ctx, r.id, []string{AllocRunning}, AllocTerminating, "", "provider reports it "+phase+"; terminating it") != nil {
		return nil
	}
	p.report.Stopped++
	return errors.Join(a.observe(ctx, r.id, phase), a.cfg.Store.RevokeAgentTokens(ctx, r.id), a.terminate(ctx, r.id, r.ref))
}

// confirmTerminating confirms a release only on terminal or authoritatively absent evidence.
func (p *reconcilePass) confirmTerminating(ctx context.Context, r ledgerRow) error {
	a := p.a
	res, ok := p.byRef[r.ref]
	detail := "termination confirmed by provider listing"
	if !ok && r.ref != "" {
		if inspector, has := a.cfg.Provider.(Inspector); has {
			call, cancel := a.call(ctx)
			inspected, found, err := inspector.InspectRef(call, r.ref)
			cancel()
			if err != nil {
				return p.uncertain(ctx, r.id, fmt.Errorf("inspect %s: %w", r.ref, err))
			}
			res, ok, detail = inspected, found, "termination confirmed by direct inspection"
		}
	}
	phase := ObservedAbsent
	if ok {
		phase = res.ObservedPhase()
	}
	switch phase {
	case ObservedAbsent, PhaseTerminal:
		if settled, err := p.childrenSettled(ctx, r); !settled {
			return err
		}
		if a.set(ctx, r.id, []string{AllocTerminating}, AllocTerminated, "", detail) == nil {
			p.report.Confirmed++
			return a.observe(ctx, r.id, phase)
		}
		return nil
	case PhaseStopping:
		return a.observe(ctx, r.id, phase) // termination in progress
	}
	p.report.TerminateRetries++
	return errors.Join(a.observe(ctx, r.id, phase), a.terminate(ctx, r.id, r.ref))
}

// exited records an unexpected exit. With a child inventory the row stays terminating, holding
// its quota, until a later pass confirms that no owned child outlived the resource.
func (p *reconcilePass) exited(ctx context.Context, r ledgerRow, phase, detail string) error {
	a := p.a
	to := AllocTerminated
	if _, ok := a.cfg.Provider.(ChildInventory); ok {
		to, detail = AllocTerminating, detail+"; confirming child cleanup"
	}
	if a.set(ctx, r.id, []string{AllocRunning}, to, "", detail) != nil {
		return nil
	}
	p.report.Exited++
	return a.observe(ctx, r.id, phase)
}

// childrenSettled reports whether no owned child of the allocation remains. It deletes every
// detached child it finds; anything left keeps the allocation cleanup_pending. Orphan rows are
// skipped: a quarantined resource's children carry the tag of the row that owns that tag, and
// are settled with it.
func (p *reconcilePass) childrenSettled(ctx context.Context, r ledgerRow) (bool, error) {
	a := p.a
	inventory, ok := a.cfg.Provider.(ChildInventory)
	if !ok || r.orphan {
		return true, nil
	}
	call, cancel := a.call(ctx)
	children, err := inventory.InspectChildren(call, a.cfg.Cluster, r.id)
	cancel()
	if err != nil {
		return false, p.uncertain(ctx, r.id, fmt.Errorf("inspect children of %s: %w", r.id, err))
	}
	var result error
	remaining := 0
	for _, c := range children {
		if c.Gone {
			continue
		}
		remaining++
		if c.Deletable {
			call, cancel := a.call(ctx)
			if err := inventory.DeleteChild(call, c); err != nil {
				result = errors.Join(result, fmt.Errorf("delete %s %s: %w", c.Kind, c.Ref, err))
			}
			cancel()
		}
	}
	if remaining == 0 {
		return true, nil
	}
	p.report.CleanupPending++
	return false, errors.Join(result, a.observe(ctx, r.id, ObservedCleanupPending))
}

// quarantineUnowned records and terminates every live listed resource that no live ledger row
// owns: untracked, duplicate, wrong-profile or post-terminal resources.
func (p *reconcilePass) quarantineUnowned(ctx context.Context, listed []ProviderResource, states map[string]string) error {
	live, err := p.a.liveRefs(ctx)
	if err != nil {
		return err
	}
	var result error
	for _, r := range listed {
		if r.ObservedPhase() == PhaseTerminal || live[r.Ref] {
			continue
		}
		reason := p.reasons[r.Ref]
		if reason == "" {
			switch states[r.AllocationID] {
			case "":
				reason = QuarantineUntracked
			case AllocTerminated, AllocFailed, AllocAbsent:
				reason = QuarantinePostTerminal
			default:
				reason = QuarantineDuplicate
			}
		}
		p.report.Orphans++
		result = errors.Join(result, p.a.quarantine(ctx, r.AllocationID, r.Ref, reason, "reconciliation"))
	}
	return result
}

// uncertain records that this pass drew no conclusion for the row.
func (p *reconcilePass) uncertain(ctx context.Context, id string, cause error) error {
	p.report.Uncertain++
	return errors.Join(cause, p.a.observe(ctx, id, ObservedUncertain))
}

// liveRefs are the provider references owned by running or terminating ledger rows.
func (a *Allocator) liveRefs(ctx context.Context) (map[string]bool, error) {
	rows, err := a.cfg.Store.pool.Query(ctx, `
SELECT provider_ref FROM app_allocations
WHERE cluster=$1 AND provider_ref IS NOT NULL AND state IN ('running','terminating')`, a.cfg.Cluster)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	live := map[string]bool{}
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			return nil, err
		}
		live[ref] = true
	}
	return live, rows.Err()
}

// observe records the last reconciliation observation under the controller lease.
func (a *Allocator) observe(ctx context.Context, id, phase string) error {
	return a.cfg.Store.inTx(ctx, a.member, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE app_allocations SET observed_phase=$2, observed_at=now() WHERE allocation_id=$1`, id, phase)
		return err
	})
}

// quarantine records a provider resource that no live ledger row owns, with its reason,
// before terminating it. Termination failures leave it visible as terminating.
func (a *Allocator) quarantine(ctx context.Context, tagID, ref, reason, why string) error {
	id := "orphan-" + ref
	err := a.cfg.Store.inTx(ctx, a.member, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
INSERT INTO app_allocations (allocation_id, cluster, app, spec_sha256, provider_ref, state, orphan, controller_id, controller_epoch, detail, quarantine_reason)
VALUES ($1,$2,'','',$3,'terminating',true,$4,$5,$6,$7)
ON CONFLICT (allocation_id) DO NOTHING`, id, a.cfg.Cluster, ref, a.member.ID, a.member.Epoch, why+": "+reason+" (tag "+tagID+")", reason)
		return err
	})
	if err != nil {
		return err
	}
	a.cfg.Logger.Warn("provider resource quarantined for cleanup", "ref", ref, "tag", tagID, "reason", reason)
	return a.terminate(ctx, id, ref)
}

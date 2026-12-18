// Package realtimetest provides in-memory fakes of realtime.Resolver and
// realtime.SessionBilling for gateway tests. They follow the interface contracts closely enough
// to exercise the gateway, and are a readable reference for the real implementations; they are
// not the ledger or the catalog.
package realtimetest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/semaphoreinf/platform/pkg/realtime"
)

// CatalogModel is one catalog alias in the fake resolver.
type CatalogModel struct {
	Owner, Name string
	// Revisions maps a revision date to its record; Current is the alias's date.
	Current   string
	Revisions map[string]Revision
	// App and OwnerOrgID serve every revision.
	App, OwnerOrgID string
	// TestMode marks a CPU fake for test keys.
	TestMode bool
}

// Revision is one dated revision.
type Revision struct {
	Licence              realtime.LicenceClass
	PriceMicrosPerMinute int64
	PlaygroundOnly       bool
	Retired              bool
	Replacement          string
}

// App is one org app in the fake resolver.
type App struct {
	Name, OrgID        string
	AdapterVersion     string // "" = not a realtime app
	MaxDurationSeconds int
	IdleTimeoutSeconds int
}

// Resolver is an in-memory realtime.Resolver.
type Resolver struct {
	mu      sync.Mutex
	Catalog map[string]CatalogModel // key owner/name
	Apps    map[string]App
	// SemaforeOrgID owns catalog apps; they resolve by app name only for it.
	SemaforeOrgID string
	// StartOnRequest marks catalog apps kept cold until a session asks (by app name).
	StartOnRequest map[string]bool
	Calls          int
}

var _ realtime.Resolver = (*Resolver)(nil)

// Resolve implements realtime.Resolver.
func (r *Resolver) Resolve(_ context.Context, ref realtime.ModelRef, caller realtime.Caller) (realtime.Resolution, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.Calls++
	if ref.Kind == realtime.RefApp {
		app, ok := r.Apps[ref.App]
		if !ok || app.OrgID != caller.OrgID {
			return realtime.Resolution{}, realtime.ErrModelNotFound
		}
		if app.AdapterVersion == "" {
			return realtime.Resolution{}, realtime.ErrModelNotRealtime
		}
		return realtime.Resolution{
			Ref: ref, ResolvedModel: app.Name, OwnerOrgID: app.OrgID, App: app.Name,
			MaxSessionSeconds: app.MaxDurationSeconds, IdleTimeoutSeconds: app.IdleTimeoutSeconds,
			AdapterVersion: app.AdapterVersion,
		}, nil
	}
	model, ok := r.Catalog[ref.Alias()]
	if !ok {
		return realtime.Resolution{}, realtime.ErrModelNotFound
	}
	date := ref.Revision
	if date == "" {
		date = model.Current
	}
	revision, ok := model.Revisions[date]
	if !ok {
		return realtime.Resolution{}, realtime.ErrModelNotFound
	}
	if revision.Retired {
		return realtime.Resolution{}, realtime.ErrModelRetired.With("revision retired; use "+revision.Replacement, "model")
	}
	if caller.Purpose != realtime.PurposePlayground {
		if revision.Licence != realtime.LicenceCommercial {
			return realtime.Resolution{}, realtime.ErrNotLicensedForAPI
		}
		if revision.PlaygroundOnly {
			return realtime.Resolution{}, realtime.ErrPlaygroundOnly
		}
	}
	return realtime.Resolution{
		Ref: ref, ResolvedModel: ref.Alias() + "@" + date, Revision: date,
		OwnerOrgID: model.OwnerOrgID, App: model.App, Licence: revision.Licence,
		Metered: true, PriceMicrosPerMinute: revision.PriceMicrosPerMinute,
		MaxSessionSeconds: 3600, IdleTimeoutSeconds: 120, AdapterVersion: "2026-12-17",
		Capabilities:   json.RawMessage(`{"protocol_version":"2026-12-17","mode":"turn"}`),
		StartOnRequest: r.StartOnRequest[model.App],
		TestMode:       model.TestMode,
	}, nil
}

// Org is one payer account in the fake billing.
type Org struct {
	BalanceMicros     int64
	Paying            bool
	MonthSpentMicros  int64
	MonthLimitMicros  int64 // 0 = none
	LiveSessionCap    int   // 0 = 20
	heldMicros        int64 // strict holds outstanding
	liveMeteredByUser map[string]int
}

type session struct {
	admission    realtime.BillingAdmission
	regime       realtime.Regime
	hold         int64
	charged      int64
	billableFrom time.Time
	endedAt      time.Time
	endReason    string
	ended        bool
	settled      bool
	refs         map[string]bool
}

// Billing is an in-memory realtime.SessionBilling with the ADR-151 §11 rules.
type Billing struct {
	mu       sync.Mutex
	Orgs     map[string]*Org
	sessions map[string]*session
	// Entries records every charge ref, in order, for assertions.
	Entries []Entry
	// FloorMicros is the paying floor; 0 means −25_000_000.
	FloorMicros int64
	// Fail, when set, is returned by every method (an unavailable ledger). Set it with
	// SetFail once sessions are running.
	Fail error
	// FailStarts fails that many Start calls before recording one.
	FailStarts int
	// SettleCalls records every session Settle was called for, failed or not.
	SettleCalls []string
}

// SetFail makes every method return err (nil restores the ledger).
func (b *Billing) SetFail(err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.Fail = err
}

// Settled reports whether Settle was called for id.
func (b *Billing) Settled(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Contains(b.SettleCalls, id)
}

// Entry is one ledger charge.
type Entry struct {
	OrgID, Ref string
	Micros     int64
}

var _ realtime.SessionBilling = (*Billing)(nil)

func (b *Billing) floor() int64 {
	if b.FloorMicros == 0 {
		return -25_000_000
	}
	return b.FloorMicros
}

func (b *Billing) live(org string) (count int, burn int64) {
	for _, s := range b.sessions {
		if s.admission.PayerOrgID == org && !s.ended {
			count++
			burn += s.admission.PriceMicrosPerMinute
		}
	}
	return count, burn
}

// Admit implements realtime.SessionBilling.
func (b *Billing) Admit(_ context.Context, a realtime.BillingAdmission) (realtime.Account, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.Fail != nil {
		return realtime.Account{}, b.Fail
	}
	if b.sessions == nil {
		b.sessions = map[string]*session{}
	}
	if s, ok := b.sessions[a.SessionID]; ok {
		return b.account(s), nil
	}
	org, ok := b.Orgs[a.PayerOrgID]
	if !ok {
		return realtime.Account{}, realtime.ErrInsufficientCredit
	}
	available := org.BalanceMicros - org.heldMicros
	if available < a.PriceMicrosPerMinute {
		return realtime.Account{}, realtime.ErrInsufficientCredit
	}
	if org.MonthLimitMicros > 0 && org.MonthSpentMicros+org.heldMicros >= org.MonthLimitMicros {
		return realtime.Account{}, realtime.ErrSpendLimitReached
	}
	count, _ := b.live(a.PayerOrgID)
	limit := org.LiveSessionCap
	if limit == 0 {
		limit = 20
	}
	if count >= limit {
		return realtime.Account{}, realtime.ErrConcurrencyLimit
	}
	if a.PlaygroundUserID != "" {
		for _, s := range b.sessions {
			if !s.ended && s.admission.PlaygroundUserID == a.PlaygroundUserID {
				return realtime.Account{}, realtime.ErrConcurrencyLimit
			}
		}
	}
	s := &session{admission: a, regime: realtime.RegimeStrict, refs: map[string]bool{}}
	if org.Paying {
		s.regime = realtime.RegimePaying
	} else {
		s.hold = min(available, a.PriceMicrosPerMinute*int64(a.MaxSessionSeconds)/60)
		if a.MaxSpendMicros > 0 {
			s.hold = min(s.hold, a.MaxSpendMicros)
		}
		org.heldMicros += s.hold
	}
	b.sessions[a.SessionID] = s
	return b.account(s), nil
}

// Start implements realtime.SessionBilling.
func (b *Billing) Start(_ context.Context, id string, at time.Time) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.Fail != nil {
		return b.Fail
	}
	if b.FailStarts > 0 {
		b.FailStarts--
		return errors.New("realtimetest: start failed")
	}
	s, ok := b.sessions[id]
	if !ok {
		return fmt.Errorf("realtimetest: unknown session %s", id)
	}
	if s.billableFrom.IsZero() {
		s.billableFrom = at
	}
	return nil
}

// Accrue implements realtime.SessionBilling.
func (b *Billing) Accrue(_ context.Context, id string, cum int64) (realtime.Account, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.Fail != nil {
		return realtime.Account{}, b.Fail
	}
	s, ok := b.sessions[id]
	if !ok || s.billableFrom.IsZero() {
		return realtime.Account{}, fmt.Errorf("realtimetest: session %s not billable", id)
	}
	b.charge(s, cum, fmt.Sprintf("session:%s:%d", id, cum))
	return b.account(s), nil
}

func (b *Billing) charge(s *session, cum int64, ref string) {
	if s.refs[ref] {
		return
	}
	s.refs[ref] = true
	due := cum*s.admission.PriceMicrosPerMinute/60 - s.charged
	if due < 0 {
		due = 0
	}
	org := b.Orgs[s.admission.PayerOrgID]
	if s.regime == realtime.RegimeStrict {
		due = min(due, s.hold)
		s.hold -= due
		org.heldMicros -= due
	}
	s.charged += due
	org.BalanceMicros -= due
	org.MonthSpentMicros += due
	b.Entries = append(b.Entries, Entry{OrgID: s.admission.PayerOrgID, Ref: ref, Micros: due})
}

// Ended records the session's release, as the directory would (ended_at and end_reason).
func (b *Billing) Ended(id string, endedAt time.Time, reason string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if s, ok := b.sessions[id]; ok && !s.ended {
		s.ended, s.endedAt, s.endReason = true, endedAt, reason
	}
}

// Settle implements realtime.SessionBilling.
func (b *Billing) Settle(_ context.Context, id string) (realtime.Account, error) {
	b.mu.Lock()
	b.SettleCalls = append(b.SettleCalls, id)
	b.mu.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.Fail != nil {
		return realtime.Account{}, b.Fail
	}
	s, ok := b.sessions[id]
	if !ok {
		return realtime.Account{}, fmt.Errorf("realtimetest: unknown session %s", id)
	}
	if !s.ended {
		return realtime.Account{}, fmt.Errorf("realtimetest: session %s not released", id)
	}
	if !s.settled {
		s.settled = true
		if !s.billableFrom.IsZero() && s.endReason != realtime.ReasonUnjoined {
			cum := int64(s.endedAt.Sub(s.billableFrom) / time.Second)
			b.charge(s, max(cum, 0), fmt.Sprintf("session:%s:end", id))
		}
		org := b.Orgs[s.admission.PayerOrgID]
		org.heldMicros -= s.hold
		s.hold = 0
	}
	return b.account(s), nil
}

func (b *Billing) account(s *session) realtime.Account {
	org := b.Orgs[s.admission.PayerOrgID]
	_, burn := b.live(s.admission.PayerOrgID)
	a := realtime.Account{
		Regime: s.regime, BalanceMicros: org.BalanceMicros, BurnMicrosPerMinute: burn,
		HoldRemainingMicros: s.hold, ChargedMicros: s.charged,
	}
	if s.regime == realtime.RegimePaying {
		a.FloorMicros = b.floor()
	}
	return a
}

// Session reports a session's billing state for assertions.
func (b *Billing) Session(id string) (billableFrom time.Time, charged int64, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s, ok := b.sessions[id]
	if !ok {
		return time.Time{}, 0, false
	}
	return s.billableFrom, s.charged, true
}

package modelintake

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Store is the catalog's operator API as the watcher uses it.
type Store interface {
	// FindRelease returns the release at repo@revision, else the newest one of repo with the
	// same weights digest, else an error wrapping ErrNotFound.
	FindRelease(ctx context.Context, repo, revision, weightsDigest string) (ReleaseMatch, error)
	CreateRelease(ctx context.Context, r Release) (StoredRelease, error)
	RecordIntake(ctx context.Context, releaseID, revision string, o Observation) error
	Cursor(ctx context.Context, watcher, filter string) (time.Time, bool, error)
	SetCursor(ctx context.Context, watcher, filter string, at time.Time) error
	ProposeLicence(ctx context.Context, releaseID string, p Proposal) (StoredProposal, error)
}

// Families serves the licence family templates. Until R4's migration 0115 adds them to the
// catalog, StaticFamilies(DefaultFamilies()) stands in.
type Families interface {
	Families(ctx context.Context) ([]Family, error)
}

// StaticFamilies is a fixed family list.
type StaticFamilies []Family

// Families returns the list.
func (s StaticFamilies) Families(context.Context) ([]Family, error) { return s, nil }

// StoredRelease is the release record as the catalog holds it.
type StoredRelease struct {
	ID           string `json:"id"`
	Repo         string `json:"repo"`
	Revision     string `json:"revision"`
	LicenceClass string `json:"licence_class"`
	State        string `json:"state"`
}

// ReleaseMatch is a found release and whether it matched by "revision" or "weights".
type ReleaseMatch struct {
	Release StoredRelease `json:"release"`
	Match   string        `json:"match"`
}

// StoredProposal is a recorded licence proposal.
type StoredProposal struct {
	ID      string `json:"id"`
	Class   string `json:"proposed_class"`
	State   string `json:"state"`
	Created bool   `json:"-"`
}

// Filter selects repos to watch: one pipeline tag or one followed org.
type Filter struct {
	PipelineTag string
	Author      string
}

// Key is the cursor key, "pipeline:<tag>" or "author:<org>".
func (f Filter) Key() string {
	if f.Author != "" {
		return "author:" + f.Author
	}
	return "pipeline:" + f.PipelineTag
}

// ParseFilter reads "pipeline:<tag>" or "author:<org>".
func ParseFilter(s string) (Filter, error) {
	kind, val, ok := strings.Cut(strings.TrimSpace(s), ":")
	if !ok || val == "" || strings.ContainsAny(val, "/?&#= ") {
		return Filter{}, fmt.Errorf("filter %q: want pipeline:<tag> or author:<org>", s)
	}
	switch kind {
	case "pipeline":
		return Filter{PipelineTag: val}, nil
	case "author":
		return Filter{Author: val}, nil
	}
	return Filter{}, fmt.Errorf("filter %q: want pipeline:<tag> or author:<org>", s)
}

// DefaultFilters are the pipeline tags the catalog's categories cover.
func DefaultFilters() []Filter {
	return []Filter{{PipelineTag: "any-to-any"}, {PipelineTag: "audio-to-audio"}, {PipelineTag: "text-to-speech"}}
}

// Drafter writes a draft wrapper for a processed release.
type Drafter interface {
	Draft(ctx context.Context, in Intake, rel StoredRelease, p Proposal) (string, error)
}

// Config sets what a watcher run covers.
type Config struct {
	Watcher  string        // cursor owner; default "hf-watcher"
	Filters  []Filter      // pipeline tags and followed orgs
	Repos    []string      // explicit repos, always processed
	MinLikes int64         // pipeline filters only: skip repos below this (followed orgs and Repos are exempt)
	FirstRun time.Duration // how far back a filter with no cursor looks; default 14 days
	MaxRepos int           // per filter per run; default 100; the cursor resumes from the last one done
	MaxPages int           // list pages per filter; default 20
}

// Result is what happened to one repo.
type Result struct {
	Repo     string `json:"repo"`
	Revision string `json:"revision,omitempty"`
	Filter   string `json:"filter,omitempty"`
	Action   string `json:"action"` // created, updated, skipped, failed, truncated
	Reason   string `json:"reason,omitempty"`
	// Retry marks a failure a later run should repeat (the network, a 429 or 5xx, the store):
	// it holds the filter's cursor. Other failures would fail the same way again, so the
	// cursor moves past them.
	Retry     bool      `json:"retry,omitempty"`
	ReleaseID string    `json:"release_id,omitempty"`
	Class     string    `json:"licence_class,omitempty"` // as the release record holds it
	Proposal  *Proposal `json:"proposal,omitempty"`
	Recorded  string    `json:"proposal_id,omitempty"`
	Draft     string    `json:"draft,omitempty"`
}

// Watcher turns new or updated Hub repos into release records and licence proposals. It is
// idempotent (a repeat run records a popularity reading and nothing else), resumable (per-filter
// cursors move only past repos fully processed) and rate-limited by its clients.
type Watcher struct {
	Clients  Clients
	Store    Store
	Families Families
	Drafter  Drafter // optional
	Config   Config
}

func (w *Watcher) cfg() Config {
	c := w.Config
	if c.Watcher == "" {
		c.Watcher = IntakeActor
	}
	if c.FirstRun <= 0 {
		c.FirstRun = 14 * 24 * time.Hour
	}
	if c.MaxRepos <= 0 {
		c.MaxRepos = 100
	}
	if c.MaxPages <= 0 {
		c.MaxPages = 20
	}
	return c
}

// RunOnce processes the explicit repos, then each filter's repos changed since its cursor,
// oldest first. A repo that fails for a retryable reason stops its filter's pass so the cursor
// never skips it; a permanent failure is reported and passed.
func (w *Watcher) RunOnce(ctx context.Context) ([]Result, error) {
	cfg := w.cfg()
	fams, err := w.Families.Families(ctx)
	if err != nil {
		return nil, fmt.Errorf("licence families: %w", err)
	}
	var out []Result
	for _, repo := range cfg.Repos {
		info, err := w.Clients.HF.Model(ctx, repo)
		if err != nil {
			if ctx.Err() != nil {
				return out, ctx.Err()
			}
			out = append(out, Result{Repo: repo, Action: "failed", Reason: err.Error(), Retry: errors.Is(err, ErrTransient)})
			continue
		}
		out = append(out, w.process(ctx, info, fams, ""))
	}
	for _, f := range cfg.Filters {
		res, err := w.runFilter(ctx, cfg, f, fams)
		out = append(out, res...)
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

func (w *Watcher) runFilter(ctx context.Context, cfg Config, f Filter, fams []Family) ([]Result, error) {
	key := f.Key()
	since, ok, err := w.Store.Cursor(ctx, cfg.Watcher, key)
	if err != nil {
		return nil, fmt.Errorf("cursor %s: %w", key, err)
	}
	if !ok {
		since = w.Clients.now().Add(-cfg.FirstRun)
	}
	items, truncated, err := w.changedSince(ctx, cfg, f, since)
	if err != nil {
		return nil, fmt.Errorf("list %s: %w", key, err)
	}
	var out []Result
	if truncated {
		// The listing is newest first: repos between the cursor and the oldest one listed were
		// not seen, so the cursor must not move past them.
		out = append(out, Result{Filter: key, Action: "truncated", Reason: fmt.Sprintf(
			"more than %d pages changed since %s; processed the newest, cursor kept (raise --max-pages or shorten --first-run)",
			cfg.MaxPages, since.UTC().Format(time.RFC3339))})
	}
	for i, it := range items {
		if i >= cfg.MaxRepos {
			break
		}
		r := w.processListed(ctx, cfg, f, it, fams)
		r.Filter = key
		out = append(out, r)
		if r.Action == "failed" && (r.Retry || ctx.Err() != nil) {
			return out, ctx.Err() // keep the cursor before this repo; the next run retries it
		}
		if truncated {
			continue
		}
		if err := w.Store.SetCursor(ctx, cfg.Watcher, key, it.LastModified); err != nil {
			return out, fmt.Errorf("cursor %s: %w", key, err)
		}
	}
	return out, nil
}

// changedSince lists repos changed at or after since, oldest first. truncated reports that the
// page cap was reached before the listing got back to since.
func (w *Watcher) changedSince(ctx context.Context, cfg Config, f Filter, since time.Time) ([]ListItem, bool, error) {
	var items []ListItem
	cursor := ""
	reached := false
	for page := 0; page < cfg.MaxPages && !reached; page++ {
		batch, next, err := w.Clients.HF.List(ctx, ListQuery{PipelineTag: f.PipelineTag, Author: f.Author}, cursor)
		if err != nil {
			return nil, false, err
		}
		for _, it := range batch {
			if it.LastModified.Before(since) {
				reached = true
				break
			}
			items = append(items, it)
		}
		if next == "" {
			reached = true
		}
		cursor = next
	}
	slices.SortStableFunc(items, func(a, b ListItem) int { return a.LastModified.Compare(b.LastModified) })
	return items, !reached, nil
}

func (w *Watcher) processListed(ctx context.Context, cfg Config, f Filter, it ListItem, fams []Family) Result {
	if !ValidRepoID(it.ID) {
		return Result{Repo: it.ID, Action: "skipped", Reason: "not a valid repo id"}
	}
	info, err := w.Clients.HF.Model(ctx, it.ID)
	switch {
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrGated):
		return Result{Repo: it.ID, Action: "skipped", Reason: err.Error()}
	case err != nil:
		return Result{Repo: it.ID, Action: "failed", Reason: err.Error(), Retry: errors.Is(err, ErrTransient)}
	}
	if f.PipelineTag != "" && info.Likes < cfg.MinLikes {
		return Result{Repo: it.ID, Revision: info.SHA, Action: "skipped", Reason: fmt.Sprintf("%d likes, below %d", info.Likes, cfg.MinLikes)}
	}
	return w.process(ctx, info, fams, f.Key())
}

// process writes one repo's release record, intake reading and licence proposal.
func (w *Watcher) process(ctx context.Context, info ModelInfo, fams []Family, filter string) Result {
	res := Result{Repo: info.ID, Revision: info.SHA, Filter: filter}
	// Reading the Hub, GitHub or a page fails permanently unless the error is transient;
	// writing the store or the draft is always worth retrying.
	fail := func(err error) Result {
		res.Action, res.Reason, res.Retry = "failed", err.Error(), errors.Is(err, ErrTransient)
		return res
	}
	failStore := func(err error) Result {
		res.Action, res.Reason, res.Retry = "failed", err.Error(), true
		return res
	}
	in, err := InspectInfo(ctx, w.Clients, info)
	if errors.Is(err, ErrUnsupportedModality) {
		res.Action, res.Reason = "skipped", err.Error()
		return res
	}
	if err != nil {
		return fail(err)
	}
	ev, err := CollectEvidence(ctx, w.Clients, in)
	if err != nil {
		return fail(err)
	}
	p := Propose(ev, fams)
	in.Release.LicenceURL = ev.TextSource.URL
	if ev.TextSource.Kind == SourceHFFile {
		in.Release.LicenceFileID = ev.TextSource.SPDX
	}
	stored, created, err := w.upsertRelease(ctx, in)
	if err != nil {
		return failStore(err)
	}
	res.ReleaseID, res.Class, res.Proposal = stored.ID, stored.LicenceClass, &p
	res.Action = "updated"
	if created {
		res.Action = "created"
	}
	sp, err := w.Store.ProposeLicence(ctx, stored.ID, p)
	if err != nil {
		return failStore(fmt.Errorf("propose licence for %s: %w", stored.ID, err))
	}
	res.Recorded = sp.ID
	if w.Drafter != nil {
		dir, err := w.Drafter.Draft(ctx, in, stored, p)
		if err != nil {
			return failStore(fmt.Errorf("draft wrapper: %w", err))
		}
		res.Draft = dir
	}
	return res
}

func (w *Watcher) upsertRelease(ctx context.Context, in Intake) (StoredRelease, bool, error) {
	o := in.Observation
	m, err := w.Store.FindRelease(ctx, in.Release.Repo, in.Release.Revision, o.WeightsDigest)
	created := false
	switch {
	case err == nil:
	case errors.Is(err, ErrNotFound):
		m.Release, err = w.Store.CreateRelease(ctx, in.Release)
		if err != nil {
			return StoredRelease{}, false, fmt.Errorf("create release %s@%s: %w", in.Release.Repo, in.Release.Revision, err)
		}
		created = true
	default:
		return StoredRelease{}, false, fmt.Errorf("find release %s: %w", in.Release.Repo, err)
	}
	if err := w.Store.RecordIntake(ctx, m.Release.ID, in.Release.Revision, o); err != nil {
		return StoredRelease{}, false, fmt.Errorf("record intake %s: %w", m.Release.ID, err)
	}
	return m.Release, created, nil
}

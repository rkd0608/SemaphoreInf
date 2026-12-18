package appdir

import (
	"context"
	"errors"
	"log/slog"
	"time"
)

// AcquireLeadership takes or renews the lease on scope for holder. Another holder's lease is
// taken only once it has lapsed by a further ttl plus the member outage grace. The leader
// stops acting within 5/3 ttl of its last successful renewal started (lead), while a takeover
// needs at least 2 ttl plus the grace, so the two never overlap even with the grace at 0. It
// reports whether holder now leads. Holders must be unique per host (--leader-id).
func (s *Store) AcquireLeadership(ctx context.Context, scope, holder string, ttl time.Duration) (bool, error) {
	if scope == "" || holder == "" || ttl <= 0 {
		return false, errors.New("appdir: leadership needs a scope, a holder and a ttl")
	}
	tag, err := s.renewalPool().Exec(ctx, `
INSERT INTO app_controller_leaders AS l (scope, holder, renewed_at, expires_at)
VALUES ($1, $2, now(), now() + make_interval(secs => $3::float8))
ON CONFLICT (scope) DO UPDATE
SET holder = EXCLUDED.holder, renewed_at = EXCLUDED.renewed_at, expires_at = EXCLUDED.expires_at
WHERE l.holder = EXCLUDED.holder OR l.expires_at <= now() - make_interval(secs => $4::float8)`,
		scope, holder, secs(ttl), s.memberGrace.Seconds()+secs(ttl))
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// HoldLeadership runs fn only while holder leads scope, until ctx ends. A standby retries every
// ttl/3. While fn runs the lease is renewed every ttl/3; if another holder takes it, or no
// renewal succeeds for ttl, fn's context is cancelled (the standby can lead only after ttl plus
// the grace, so the two never act together) and holder goes back to standby. fn returning on
// its own (a lost member lease) also returns to standby, which re-acquires at once.
func HoldLeadership(ctx context.Context, s *Store, scope, holder string, ttl time.Duration, log *slog.Logger, fn func(context.Context) error) error {
	if log == nil {
		log = slog.Default()
	}
	every := ttl / 3
	standby := false
	for {
		attempt := time.Now()
		ok, err := s.AcquireLeadership(ctx, scope, holder, ttl)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if ok {
			if standby {
				log.Info("controller took leadership", "scope", scope, "holder", holder)
			}
			standby = false
			err := lead(ctx, s, scope, holder, ttl, attempt, log, fn)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			log.Warn("controller leadership ended", "scope", scope, "holder", holder, "error", err)
		} else if !standby {
			if err != nil {
				log.Warn("controller leadership unavailable", "scope", scope, "error", err)
			} else {
				log.Info("controller on standby", "scope", scope, "holder", holder)
				standby = true
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(every):
		}
	}
}

// lead runs fn under a renewed lease and returns when fn returns or leadership is lost.
func lead(ctx context.Context, s *Store, scope, holder string, ttl time.Duration, lastOK time.Time, log *slog.Logger, fn func(context.Context) error) error {
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- fn(run) }()
	ticker := time.NewTicker(ttl / 3)
	defer ticker.Stop()
	for {
		select {
		case err := <-done:
			return err
		case <-ticker.C:
			// The lease starts no earlier than the call, so time it from before the call.
			attempt := time.Now()
			call, stop := context.WithTimeout(ctx, ttl/3)
			ok, err := s.AcquireLeadership(call, scope, holder, ttl)
			stop()
			switch {
			case err == nil && ok:
				lastOK = attempt
				continue
			case err == nil:
				log.Warn("controller leadership taken by another holder", "scope", scope)
			case time.Since(lastOK) < ttl:
				continue
			default:
				log.Warn("controller leadership not renewed within its ttl", "scope", scope, "error", err)
			}
			cancel()
			<-done
			return errors.New("appdir: controller leadership lost")
		}
	}
}

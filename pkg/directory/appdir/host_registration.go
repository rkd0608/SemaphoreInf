package appdir

import (
	"context"
	"net/netip"

	"github.com/jackc/pgx/v5"
)

// RegisterReviewedHost records existing capacity under the live controller. The
// caller must obtain identity from fresh independent provider inspection, never
// from the registration file. This does not create a VM or mark capacity ready.
// Registration is atomic with quota accounting and cannot adopt an unresolved
// physical create or replace an existing ref/epoch.
func (s *Store) RegisterReviewedHost(ctx context.Context, c Member, spec HostSpec, limits HostLimits, epoch int64, identity HostIdentity) (WorkerHost, error) {
	var out WorkerHost
	ip, err := netip.ParseAddr(identity.PrivateHost)
	if err != nil || !ip.IsPrivate() || identity.Ref == "" || identity.Profile != spec.Profile || identity.Placement != spec.Placement || epoch < 1 || spec.validate() != nil || !limits.valid() || !hostDigestPattern.MatchString(spec.AgentSHA256) || !hostDigestPattern.MatchString(spec.LaunchConfigSHA256) || (spec.GPUs > 0 && !hostDigestPattern.MatchString(spec.RuntimeProfileSHA256)) {
		return out, ErrInvalid
	}
	err = s.inTx(ctx, c, func(tx pgx.Tx) error {
		if err := hostActor(ctx, tx, c, KindController); err != nil {
			return err
		}
		h, err := createHostIntentTx(ctx, tx, c, spec, limits)
		if err != nil {
			return err
		}
		if h.Epoch != epoch {
			return ErrFenced
		}
		if h.State == "intent" {
			if _, err := tx.Exec(ctx, `UPDATE app_worker_hosts SET state='booting',provider_ref=$2,updated_at=now() WHERE host_id=$1`, spec.ID, identity.Ref); err != nil {
				return err
			}
			h.State = "booting"
			h.Ref = identity.Ref
		} else if (h.State != "booting" && h.State != "ready" && h.State != "draining") || h.Ref != identity.Ref {
			return ErrStateConflict
		}
		out = h
		return nil
	})
	return out, err
}

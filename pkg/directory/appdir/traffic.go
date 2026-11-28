package appdir

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

var ErrSuspensionPending = errors.New("appdir: suspension is still draining sessions or confirming worker stops")

// SetOrgAppTraffic changes admission under the same registry lock used by session claims.
func (s *Store) SetOrgAppTraffic(ctx context.Context, token, org, app, action string) (OrgApp, error) {
	var mode string
	switch action {
	case "pause":
		mode = "paused"
	case "suspend":
		mode = "suspended"
	case "resume":
		mode = "open"
	default:
		return OrgApp{}, ErrNotFound
	}
	var result OrgApp
	err := s.orgTx(ctx, token, org, OrgWriteDeploy, true, func(tx pgx.Tx, actor orgActor) error {
		current, err := lockOrgApp(ctx, tx, org, app)
		if err != nil {
			return err
		}
		// A started delete cannot be paused or resumed out of its drain.
		if deleting, err := orgAppDeleteRequested(ctx, tx, org, app); err != nil {
			return err
		} else if deleting {
			return ErrOrgConflict
		}
		if current.State != "active" || (current.AdmissionMode == "suspended" && action == "pause") {
			return ErrOrgConflict
		}
		if current.AdmissionMode == mode {
			result = current
			return nil
		}
		if current.AdmissionMode == "suspended" && current.TrafficPhase != "suspended" {
			return ErrSuspensionPending
		}
		if _, err := tx.Exec(ctx, `UPDATE app_org_revision_state SET admission_mode=$3 WHERE org_id=$1 AND app=$2`, org, app, mode); err != nil {
			return err
		}
		result, err = readOrgApp(ctx, tx, org, app)
		if err != nil {
			return err
		}
		return auditOrg(ctx, tx, org, actor, "app."+action, app)
	})
	return result, err
}

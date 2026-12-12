package appdir

import (
	"context"
	"github.com/jackc/pgx/v5"
)

// QuarantineFailedHosts fences the entire parent after host authority expires.
// Physical costs, devices and reservations remain held until separately proved
// cleanup; workload usage ends once at the last confirmed child renewal.
func (s *Store) QuarantineFailedHosts(ctx context.Context, c Member, pool string) error {
	return s.inTx(ctx, c, func(tx pgx.Tx) error {
		if err := hostActor(ctx, tx, c, KindController); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT h.host_id FROM app_worker_hosts h LEFT JOIN app_members m ON m.member_id=h.host_id AND m.epoch=h.agent_epoch AND m.kind='host' WHERE h.pool=$1 AND h.controller_id=$2 AND h.controller_epoch=$3 AND h.state IN ('ready','draining') AND (m.member_id IS NULL OR m.expires_at<=clock_timestamp()) ORDER BY h.host_id FOR UPDATE OF h`, pool, c.ID, c.Epoch)
		if err != nil {
			return err
		}
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			ids = append(ids, id)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		for _, id := range ids {
			// Lock admission rows before settling sessions, so an admission racing this
			// transaction cannot appear after the session-end query.
			locked, err := tx.Query(ctx, `SELECT r.replica_id FROM app_replicas r JOIN app_host_assignments a ON a.allocation_id=r.agent_id WHERE a.host_id=$1 ORDER BY r.replica_id FOR UPDATE OF r`, id)
			if err != nil {
				return err
			}
			for locked.Next() {
				var rid string
				if err := locked.Scan(&rid); err != nil {
					locked.Close()
					return err
				}
			}
			err = locked.Err()
			locked.Close()
			if err != nil {
				return err
			}
			if _, _, err := settleAgentReplicas(ctx, tx, `r.agent_id IN (SELECT allocation_id FROM app_host_assignments WHERE host_id=$1 AND state<>'released')`, id); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE app_host_assignments SET state='quarantined',updated_at=now() WHERE host_id=$1 AND state<>'released'`, id); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE app_worker_hosts SET state='quarantined',host_epoch=host_epoch+1,agent_epoch=NULL,updated_at=now() WHERE host_id=$1`, id); err != nil {
				return err
			}
		}
		return nil
	})
}

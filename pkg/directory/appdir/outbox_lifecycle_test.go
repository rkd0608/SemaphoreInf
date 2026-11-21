package appdir

import "testing"

// P22-A1: a waiting session and a revision's deployment lifecycle write outbox events in the
// same transaction, so the live stream and ClickHouse rollups see them.
func TestPgOutboxWaitingAndDeploymentEvents(t *testing.T) {
	ctx := t.Context()
	f := newCostFixture(t, ctx)
	if err := f.Migrate(ctx, "../../../infra/migrations/0072_outbox_waiting_and_deployments.sql"); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `INSERT INTO app_waiters (waiter_id, app, gateway_id, expires_at, reason) VALUES
('wait_1',$1,'gw_1',clock_timestamp()+interval '1 minute','capacity')`, f.app)
	f.exec(t, `DELETE FROM app_waiters WHERE waiter_id='wait_1'`)
	f.exec(t, `INSERT INTO app_org_deployment_operations
(operation_id, org_id, app, revision_id, idempotency_key, request_hash, state)
VALUES ('op_1',$1,$2,'rev_cost_1','idem_1','hash_1','staged')`, f.org, f.app)
	f.exec(t, `UPDATE app_org_deployment_operations SET state='cancelled' WHERE operation_id='op_1'`)
	f.exec(t, `INSERT INTO app_org_revisions (revision_id, org_id, app, spec, spec_sha256, secret_versions)
VALUES ('rev_cost_2',$1,$2,'{}'::jsonb,'spec-a','{}')`, f.org, f.app)
	f.exec(t, `UPDATE app_org_revision_state SET active_revision_id='rev_cost_2' WHERE org_id=$1 AND app=$2`, f.org, f.app)

	kinds := map[string]int{}
	rows, err := f.pool.Query(ctx, `SELECT kind, count(*) FROM app_events WHERE tenant_id=$1 GROUP BY kind`, f.org)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var kind string
		var n int
		if err := rows.Scan(&kind, &n); err != nil {
			t.Fatal(err)
		}
		kinds[kind] = n
	}
	rows.Close()
	for kind, want := range map[string]int{"session.waiting": 1, "session.waiting_ended": 1, "deployment.staged": 1, "deployment.cancelled": 1, "deployment.promoted": 1} {
		if kinds[kind] != want {
			t.Fatalf("%s events = %d, want %d (all %v)", kind, kinds[kind], want, kinds)
		}
	}
	var from, to string
	if err := f.pool.QueryRow(ctx, `SELECT fields->>'from', fields->>'to' FROM app_events
WHERE tenant_id=$1 AND kind='deployment.promoted'`, f.org).Scan(&from, &to); err != nil || from != "rev_cost_1" || to != "rev_cost_2" {
		t.Fatalf("promotion fields %q -> %q: %v", from, to, err)
	}
}

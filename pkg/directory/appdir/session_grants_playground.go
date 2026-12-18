package appdir

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/realtime"
)

// PlaygroundConnectSeconds is how long a playground client secret may wait to connect.
const PlaygroundConnectSeconds = 60

// IssuePlaygroundGrant mints a playground client secret for a console user of org (Plan 39
// §9a). As with the console's try keys, the issuer is a realtime:mint key that lives only as
// long as the connect window, recorded as created by the user, so redemption, revocation and
// audit work as for any client secret. The grant is locked to the playground limits; the
// payer is org, whose billing admits it in the strict regime at connect.
//
// resolve builds the request once the user is authorized for org, so an unauthenticated
// caller learns nothing about the org's models; its error is returned unchanged.
func (s *Store) IssuePlaygroundGrant(ctx context.Context, token, org string, resolve func(context.Context) (RealtimeGrantRequest, error)) (SessionGrant, error) {
	var grant SessionGrant
	err := s.orgTx(ctx, token, org, orgTryApp, true, func(tx pgx.Tx, actor orgActor) error {
		if actor.kind != "human" {
			return ErrForbidden
		}
		req, err := resolve(ctx)
		if err != nil {
			return err
		}
		req.Purpose, req.Test, req.Simulate = realtime.PurposePlayground, false, nil
		req.ConnectSeconds = PlaygroundConnectSeconds
		req.MaxSessionSeconds = realtime.PlaygroundMaxSessionSeconds
		req.PlaygroundUserID = actor.id
		if !req.valid() {
			return ErrOrgConflict
		}
		key, err := insertOrgServiceKey(ctx, tx, org, OrgServiceKey{Name: "playground", Scopes: []string{OrgRealtimeMint}}, PlaygroundConnectSeconds)
		if err != nil {
			return fmt.Errorf("appdir: playground issuer: %w", err)
		}
		if _, err := tx.Exec(ctx, `UPDATE app_org_service_keys SET created_by=$2 WHERE key_id=$1`, key.ID, actor.id); err != nil {
			return fmt.Errorf("appdir: playground issuer owner: %w", err)
		}
		if grant, err = insertRealtimeGrant(ctx, tx, key.ID, org, false, req); err != nil {
			return err
		}
		return auditOrg(ctx, tx, org, actor, "realtime.playground_secret", key.ID)
	})
	if err != nil {
		return SessionGrant{}, err
	}
	return grant, nil
}

// ReadyReplicas counts the ready replicas of owner's app on its current spec: start-on-request
// models record a start only when there are none (ADR-152, Plan 39 §9a).
func (s *Store) ReadyReplicas(ctx context.Context, owner, app string) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `
SELECT count(*) FROM app_replicas r
JOIN app_registry g ON g.app=r.app AND g.spec_sha256=r.spec_sha256
WHERE g.tenant_id=$1 AND g.app=$2 AND g.state='active' AND r.state='ready'`, owner, app).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("appdir: ready replicas: %w", err)
	}
	return n, nil
}

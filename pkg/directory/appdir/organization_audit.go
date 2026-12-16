package appdir

import (
	"context"
	"crypto/rand"
	"time"

	"github.com/jackc/pgx/v5"
)

type OrgAuditEvent struct {
	ID        int64     `json:"id"`
	ActorKind string    `json:"actor_kind"`
	ActorID   string    `json:"actor_id"`
	Action    string    `json:"action"`
	Target    string    `json:"target"`
	CreatedAt time.Time `json:"created_at"`
	Result    string    `json:"result"`
	RequestID string    `json:"request_id,omitempty"`
	AppID     string    `json:"app_id,omitempty"`
	// ActorLabel names the actor for people: a member's email or a service key's name.
	// Empty for system and operator actors, whose IDs already say who they are.
	ActorLabel string `json:"actor_label,omitempty"`
}

type orgAuditRequestKey struct{}

// WithOrgAuditRequest creates a server-owned identifier shared by the response and its audit events.
func WithOrgAuditRequest(ctx context.Context) (context.Context, string) {
	id := "req_" + rand.Text()
	return context.WithValue(ctx, orgAuditRequestKey{}, id), id
}

func auditOrg(ctx context.Context, tx pgx.Tx, org string, actor orgActor, action, target string) error {
	return auditOrgResult(ctx, tx, org, actor, action, target, "succeeded")
}

func auditOrgResult(ctx context.Context, tx pgx.Tx, org string, actor orgActor, action, target, result string) error {
	requestID, _ := ctx.Value(orgAuditRequestKey{}).(string)
	if requestID == "" {
		requestID = "req_" + rand.Text()
	}
	_, err := tx.Exec(ctx, `
INSERT INTO app_org_audit (org_id,actor_kind,actor_id,action,target,result,request_id)
VALUES ($1,$2,$3,$4,$5,$6,$7)`, org, actor.kind, actor.id, action, target, result, requestID)
	return err
}

func (s *Store) OrgAudit(ctx context.Context, token, org string) ([]OrgAuditEvent, error) {
	var events []OrgAuditEvent
	err := s.orgTx(ctx, token, org, orgManage, false, func(tx pgx.Tx, _ orgActor) error {
		rows, err := tx.Query(ctx, `
SELECT event_id,actor_kind,actor_id,action,target,created_at,result,COALESCE(request_id,''),COALESCE(to_jsonb(a)->>'app_id',''),
  COALESCE(CASE a.actor_kind
    WHEN 'human' THEN (SELECT u.email FROM app_local_identities u WHERE u.subject=a.actor_id)
    WHEN 'service_key' THEN (SELECT k.name FROM app_org_service_keys k WHERE k.key_id=a.actor_id AND k.org_id=a.org_id)
  END,'')
FROM app_org_audit a WHERE org_id=$1 ORDER BY event_id DESC LIMIT 100`, org)
		if err != nil {
			return err
		}
		events, err = pgx.CollectRows(rows, pgx.RowToStructByPos[OrgAuditEvent])
		return err
	})
	return events, err
}

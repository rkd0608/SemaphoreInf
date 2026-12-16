package appdir

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

var ErrListRequiresPaging = errors.New("appdir: list requires cursor pagination")

type OrganizationsPage struct {
	Organizations []Organization `json:"organizations"`
	NextCursor    string         `json:"next_cursor,omitempty"`
}
type MembersPage struct {
	Members    []OrgMember `json:"members"`
	NextCursor string      `json:"next_cursor,omitempty"`
}
type CreditEntriesPage struct {
	Charges    []CreditEntry `json:"charges"`
	NextCursor string        `json:"next_cursor,omitempty"`
}
type listCursor struct {
	Kind, Scope, After string
	At                 time.Time
}

func decodeListCursor(raw, kind, scope string) (listCursor, error) {
	c := listCursor{Kind: kind, Scope: scope}
	if raw == "" {
		return c, nil
	}
	if len(raw) > 4096 {
		return c, ErrInvalid
	}
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || json.Unmarshal(b, &c) != nil || c.Kind != kind || c.Scope != scope || c.After == "" {
		return c, ErrInvalid
	}
	return c, nil
}
func encodeListCursor(c listCursor) string {
	b, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(b)
}
func (s *Store) OrganizationsPage(ctx context.Context, token, cursor string) (OrganizationsPage, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out := OrganizationsPage{Organizations: []Organization{}}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	actor, err := lookupOrgActor(ctx, tx, token)
	if err != nil {
		return out, err
	}
	if actor.kind != "human" {
		return out, ErrForbidden
	}
	c, err := decodeListCursor(cursor, "organizations", actor.id)
	if err != nil {
		return out, err
	}
	rows, err := tx.Query(ctx, `SELECT o.org_id,o.name,m.role,
 CASE WHEN o.archived_at IS NOT NULL THEN 'archived' WHEN o.archive_requested_at IS NOT NULL THEN 'archiving' ELSE 'active' END
 FROM app_org_members m JOIN app_organizations o USING(org_id)
 WHERE m.subject=$1 AND o.org_id>$2 ORDER BY o.org_id LIMIT 101`, actor.id, c.After)
	if err != nil {
		return out, err
	}
	out.Organizations, err = pgx.CollectRows(rows, pgx.RowToStructByPos[Organization])
	if len(out.Organizations) > 100 {
		out.Organizations = out.Organizations[:100]
		c.After = out.Organizations[99].ID
		out.NextCursor = encodeListCursor(c)
	}
	return out, err
}
func (s *Store) OrgMembersPage(ctx context.Context, token, org, cursor string) (MembersPage, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out := MembersPage{Members: []OrgMember{}}
	err := s.orgTx(ctx, token, org, orgManage, false, func(tx pgx.Tx, _ orgActor) error {
		c, err := decodeListCursor(cursor, "members", org)
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT m.subject,i.email,m.role FROM app_org_members m JOIN app_local_identities i USING(subject)
 WHERE m.org_id=$1 AND m.subject>$2 ORDER BY m.subject LIMIT 101`, org, c.After)
		if err != nil {
			return err
		}
		out.Members, err = pgx.CollectRows(rows, pgx.RowToStructByPos[OrgMember])
		if len(out.Members) > 100 {
			out.Members = out.Members[:100]
			c.After = out.Members[99].Subject
			out.NextCursor = encodeListCursor(c)
		}
		return err
	})
	return out, err
}

package appdir

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

type OrgInvite struct {
	ID        string    `json:"id"`
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
}

type OrgInviteMetadata struct {
	ID          string     `json:"id"`
	Email       string     `json:"email"`
	Role        string     `json:"role"`
	InvitedBy   string     `json:"invited_by"`
	State       string     `json:"state"`
	ExpiresAt   time.Time  `json:"expires_at"`
	RedeemedAt  *time.Time `json:"redeemed_at,omitempty"`
	CancelledAt *time.Time `json:"cancelled_at,omitempty"`
	ReplacedBy  string     `json:"replaced_by,omitempty"`
}

type OrgInvitePage struct {
	Invitations []OrgInviteMetadata `json:"invitations"`
	Next        string              `json:"next,omitempty"`
}

func (s *Store) InviteOrgMember(ctx context.Context, token, org, email, role string) (OrgInvite, error) {
	var invite OrgInvite
	err := s.orgTx(ctx, token, org, orgManage, true, func(tx pgx.Tx, actor orgActor) error {
		if !canInvite(actor.role, role) {
			return ErrForbidden
		}
		var err error
		invite, err = insertOrgInvite(ctx, tx, org, email, role, actor.id)
		if err != nil {
			return err
		}
		return auditOrg(ctx, tx, org, actor, "invitation.create", invite.ID)
	})
	return invite, err
}

func insertOrgInvite(ctx context.Context, tx pgx.Tx, org, email, role, inviter string) (OrgInvite, error) {
	invite := OrgInvite{ID: newOrgID("iv_"), Token: newOrgID("inv_")}
	err := tx.QueryRow(ctx, `
INSERT INTO app_org_invites (invite_id,org_id,token_hash,email,role,invited_by,expires_at)
VALUES ($1,$2,$3,$4,$5,$6,clock_timestamp()+interval '24 hours') RETURNING expires_at`,
		invite.ID, org, hashKey(invite.Token), email, role, inviter).Scan(&invite.ExpiresAt)
	return invite, err
}

func (s *Store) OrgInvitations(ctx context.Context, token, org, after string) (OrgInvitePage, error) {
	const pageSize = 100
	var page OrgInvitePage
	err := s.orgTx(ctx, token, org, orgManage, false, func(tx pgx.Tx, _ orgActor) error {
		rows, err := tx.Query(ctx, `
SELECT invite_id,email,role,invited_by,
       CASE WHEN redeemed_at IS NOT NULL THEN 'redeemed'
            WHEN cancelled_at IS NOT NULL THEN 'cancelled'
            WHEN expires_at<=statement_timestamp() THEN 'expired' ELSE 'pending' END,
       expires_at,redeemed_at,cancelled_at,COALESCE(replaced_by,'')
FROM app_org_invites WHERE org_id=$1 AND invite_id>$2 ORDER BY invite_id LIMIT $3`, org, after, pageSize+1)
		if err != nil {
			return err
		}
		page.Invitations, err = pgx.CollectRows(rows, pgx.RowToStructByPos[OrgInviteMetadata])
		if len(page.Invitations) > pageSize {
			page.Invitations = page.Invitations[:pageSize]
			page.Next = page.Invitations[pageSize-1].ID
		}
		return err
	})
	return page, err
}

func readManageableInvite(ctx context.Context, tx pgx.Tx, actor orgActor, org, inviteID string) (OrgInviteMetadata, error) {
	var invite OrgInviteMetadata
	err := tx.QueryRow(ctx, `
SELECT email,role,redeemed_at,cancelled_at FROM app_org_invites WHERE org_id=$1 AND invite_id=$2`, org, inviteID).
		Scan(&invite.Email, &invite.Role, &invite.RedeemedAt, &invite.CancelledAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return OrgInviteMetadata{}, ErrNotFound
	}
	if err != nil {
		return OrgInviteMetadata{}, err
	}
	if !canInvite(actor.role, invite.Role) {
		return OrgInviteMetadata{}, ErrForbidden
	}
	return invite, nil
}

func (s *Store) CancelOrgInvite(ctx context.Context, token, org, inviteID string) error {
	return s.orgTx(ctx, token, org, orgManage, true, func(tx pgx.Tx, actor orgActor) error {
		invite, err := readManageableInvite(ctx, tx, actor, org, inviteID)
		if err != nil || invite.CancelledAt != nil {
			return err
		}
		if invite.RedeemedAt != nil {
			return ErrOrgConflict
		}
		if _, err := tx.Exec(ctx, `UPDATE app_org_invites SET cancelled_at=clock_timestamp() WHERE org_id=$1 AND invite_id=$2`, org, inviteID); err != nil {
			return err
		}
		return auditOrg(ctx, tx, org, actor, "invitation.cancel", inviteID)
	})
}

// ResendOrgInvite replaces an unredeemed invitation, including one that has expired.
// The organization lock serializes replacement against cancellation and redemption.
func (s *Store) ResendOrgInvite(ctx context.Context, token, org, inviteID string) (OrgInvite, error) {
	var replacement OrgInvite
	err := s.orgTx(ctx, token, org, orgManage, true, func(tx pgx.Tx, actor orgActor) error {
		invite, err := readManageableInvite(ctx, tx, actor, org, inviteID)
		if err != nil {
			return err
		}
		if invite.RedeemedAt != nil || invite.CancelledAt != nil {
			return ErrOrgConflict
		}
		replacement, err = insertOrgInvite(ctx, tx, org, invite.Email, invite.Role, actor.id)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
UPDATE app_org_invites SET cancelled_at=clock_timestamp(),replaced_by=$3 WHERE org_id=$1 AND invite_id=$2`,
			org, inviteID, replacement.ID); err != nil {
			return err
		}
		return auditOrg(ctx, tx, org, actor, "invitation.resend", inviteID)
	})
	return replacement, err
}

func (s *Store) RedeemOrgInvite(ctx context.Context, token, org, inviteToken string) (OrgMember, error) {
	var member OrgMember
	err := s.orgTx(ctx, token, org, "", true, func(tx pgx.Tx, actor orgActor) error {
		var inviteID, role, inviterRole string
		err := tx.QueryRow(ctx, `
SELECT i.invite_id,i.role,m.role FROM app_org_invites i
JOIN app_org_members m ON m.org_id=i.org_id AND m.subject=i.invited_by
WHERE i.org_id=$1 AND i.token_hash=$2 AND i.email=$3 AND i.redeemed_at IS NULL
  AND i.cancelled_at IS NULL AND i.expires_at>clock_timestamp()`, org, hashKey(inviteToken), actor.email).Scan(&inviteID, &role, &inviterRole)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && !canInvite(inviterRole, role)) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `
INSERT INTO app_org_members (org_id,subject,role) VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`, org, actor.id, role)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrOrgConflict
		}
		if _, err := tx.Exec(ctx, "UPDATE app_org_invites SET redeemed_at=now() WHERE invite_id=$1", inviteID); err != nil {
			return err
		}
		member = OrgMember{Subject: actor.id, Email: actor.email, Role: role}
		return auditOrg(ctx, tx, org, actor, "invitation.redeem", inviteID)
	})
	return member, err
}

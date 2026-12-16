package appdir

import (
	"errors"
	"fmt"
	"testing"
)

func TestPgAuditLists101AndCharges51(t *testing.T) {
	f := newCreditFixture(t)
	ctx := t.Context()
	var owner string
	if err := f.pool.QueryRow(ctx, "SELECT subject FROM app_org_members WHERE org_id=$1", f.org).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 100; i++ {
		subject := fmt.Sprintf("page-member-%03d", i)
		_, _, err := f.IssueLocalIdentity(ctx, subject, subject+"@example.test")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.pool.Exec(ctx, "INSERT INTO app_org_members(org_id,subject,role) VALUES($1,$2,'viewer')", f.org, subject); err != nil {
			t.Fatal(err)
		}
		if _, err := f.CreateOrganization(ctx, f.owner, fmt.Sprintf("list-org-%03d", i)); err != nil {
			t.Fatal(err)
		}
	}
	orgs, err := f.OrganizationsPage(ctx, f.owner, "")
	if err != nil || len(orgs.Organizations) != 100 || orgs.NextCursor == "" {
		t.Fatal(orgs, err)
	}
	tail, err := f.OrganizationsPage(ctx, f.owner, orgs.NextCursor)
	if err != nil || len(tail.Organizations) != 1 || tail.NextCursor != "" {
		t.Fatal(tail, err)
	}
	if _, err := f.Organizations(ctx, f.owner); !errors.Is(err, ErrListRequiresPaging) {
		t.Fatal("legacy silent truncation", err)
	}
	members, err := f.OrgMembersPage(ctx, f.owner, f.org, "")
	if err != nil || len(members.Members) != 100 || members.NextCursor == "" {
		t.Fatal(members, err)
	}
	last, err := f.OrgMembersPage(ctx, f.owner, f.org, members.NextCursor)
	if err != nil || len(last.Members) != 1 {
		t.Fatal(last, err)
	}
	// Every continuation rechecks membership; an owner removed after page one cannot continue.
	other, _, err := f.IssueLocalIdentity(ctx, "page-other", "other@example.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.OrgMembersPage(ctx, other, f.org, members.NextCursor); !errors.Is(err, ErrNotFound) {
		t.Fatal("nonmember page", err)
	}
	for i := 0; i < 51; i++ {
		if _, err := f.GrantCredit(ctx, f.org, 1, fmt.Sprintf("fixture-page-%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.pool.Exec(ctx, "UPDATE app_org_credit_entries SET created_at='2026-12-01' WHERE org_id=$1", f.org); err != nil {
		t.Fatal(err)
	}
	p, err := f.CreditEntriesPage(ctx, f.owner, f.org, "")
	if err != nil || len(p.Charges) != 50 || p.NextCursor == "" {
		t.Fatal(p, err)
	}
	q, err := f.CreditEntriesPage(ctx, f.owner, f.org, p.NextCursor)
	if err != nil || len(q.Charges) != 1 || q.NextCursor != "" {
		t.Fatal(q, err)
	}
	for _, e := range p.Charges {
		if e.ID == q.Charges[0].ID {
			t.Fatal("duplicate equal timestamp")
		}
	}
	if _, err := f.CreditEntriesPage(ctx, other, f.org, p.NextCursor); !errors.Is(err, ErrNotFound) {
		t.Fatal("foreign charge page", err)
	}
	viewer := f.member(t, "viewer")
	if _, err := f.OrgMembersPage(ctx, viewer, f.org, members.NextCursor); !errors.Is(err, ErrForbidden) {
		t.Fatal("viewer management", err)
	}
	if _, err := f.pool.Exec(ctx, "DELETE FROM app_org_members WHERE org_id=$1 AND subject=$2", f.org, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := f.OrgMembersPage(ctx, f.owner, f.org, members.NextCursor); !errors.Is(err, ErrNotFound) {
		t.Fatal("revoked continuation", err)
	}
}

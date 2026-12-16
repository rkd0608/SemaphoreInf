package appdir

import (
	"errors"
	"slices"
	"testing"
)

func TestPgRetainedIssuerCannotMintAfterRevocation(t *testing.T) {
	f := newPreparedFleet(t)
	issuer, err := f.s.IssueOrgAppSessionKey(f.ctx, f.key, f.org, fleetApp, "cached-cli-issuer", 300)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.IssueSessionGrant(f.ctx, issuer.Token, f.org, fleetApp, 60); err != nil {
		t.Fatal(err)
	}
	if err := f.s.RevokeOrgServiceKey(f.ctx, f.key, f.org, issuer.ID); err != nil {
		t.Fatal(err)
	}
	// Retain exactly the token held by a client's grant-source closure; no TTL wait.
	if _, err := f.s.IssueSessionGrant(f.ctx, issuer.Token, f.org, fleetApp, 60); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("revoked cached issuer: %v", err)
	}
}

func TestPgRegistryAccountingRetainsDeletedRepositoryUntilRemovalReceipt(t *testing.T) {
	f := newPreparedFleet(t)
	counted := func() bool {
		storage, err := f.s.OrgRegistryStorage(f.ctx, f.org)
		if err != nil {
			t.Fatal(err)
		}
		return slices.Contains(storage.Apps, fleetApp)
	}
	if !counted() {
		t.Fatal("active repository missing from accounting")
	}
	deleted, err := f.s.DeleteOrgApp(f.ctx, f.key, f.org, fleetApp)
	if err != nil {
		t.Fatal(err)
	}
	if deleted.Phase != "deleted" {
		t.Fatalf("delete did not settle: %+v", deleted)
	}
	if !counted() {
		t.Fatal("retained repository disappeared from accounting")
	}
	// Simulate only the provider deletion receipt. This is not a live registry proof.
	f.exec(`UPDATE app_org_revision_state SET repository_deleted_at=clock_timestamp() WHERE org_id=$1 AND app=$2`, f.org, fleetApp)
	if counted() {
		t.Fatal("confirmed removed repository still counted")
	}
}

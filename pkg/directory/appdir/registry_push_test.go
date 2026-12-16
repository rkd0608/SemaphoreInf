package appdir

import (
	"errors"
	"testing"
)

// TestPgRegistryPushAuthorization checks ADR-118's credential gate: deploy:write is required,
// another organization gets nothing, every issuance is audited, and issuance is rate limited.
func TestPgRegistryPushAuthorization(t *testing.T) {
	s := newOrgRolloutTestStore(t)
	ctx := t.Context()
	owner, _, err := s.IssueLocalIdentity(ctx, "push-owner", "push-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	outsider, _, err := s.IssueLocalIdentity(ctx, "push-outsider", "push-outsider@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := s.CreateOrganization(ctx, owner, "push")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateOrganization(ctx, outsider, "other"); err != nil {
		t.Fatal(err)
	}
	if err := s.AuthorizeRegistryPush(ctx, owner, org.ID, "my-app"); err != nil {
		t.Fatalf("owner refused: %v", err)
	}
	if err := s.AuthorizeRegistryPush(ctx, outsider, org.ID, "my-app"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("outsider err = %v, want ErrNotFound", err)
	}
	reader, err := s.IssueOrgServiceKey(ctx, owner, org.ID, "reader", []string{OrgReadUsage}, 3600)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AuthorizeRegistryPush(ctx, reader.Token, org.ID, "my-app"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("usage-only key err = %v, want ErrForbidden", err)
	}
	deployer, err := s.IssueOrgServiceKey(ctx, owner, org.ID, "ci", []string{OrgWriteDeploy}, 3600)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AuthorizeRegistryPush(ctx, deployer.Token, org.ID, "my-app"); err != nil {
		t.Fatalf("deploy key refused: %v", err)
	}
	if err := s.AuthorizeRegistryPush(ctx, owner, org.ID, "Not_Valid"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid app err = %v, want ErrInvalid", err)
	}
	events, err := s.OrgAudit(ctx, owner, org.ID)
	if err != nil {
		t.Fatal(err)
	}
	issued := 0
	labels := map[string]bool{}
	for _, e := range events {
		if e.Action == registryPushAuditAction && e.Target == "my-app" {
			issued++
			// A member is labelled by email, a service key by its name.
			switch {
			case e.ActorKind == "human" && e.ActorID == "push-owner":
				labels["owner"] = e.ActorLabel == "push-owner@example.test"
			case e.ActorKind == "service_key" && e.ActorID == deployer.ID:
				labels["key"] = e.ActorLabel == "ci"
			}
		}
	}
	if !labels["owner"] || !labels["key"] {
		t.Fatalf("actor labels %v in %+v", labels, events)
	}
	if issued != 2 {
		t.Fatalf("audited %d issuances, want 2", issued)
	}
	// The per-app limit counts recent issuances; another app has its own budget.
	for range registryPushPerMinute - 2 {
		if err := s.AuthorizeRegistryPush(ctx, owner, org.ID, "my-app"); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.AuthorizeRegistryPush(ctx, owner, org.ID, "my-app"); !errors.Is(err, ErrRegistryPushRateLimited) {
		t.Fatalf("over-limit err = %v, want ErrRegistryPushRateLimited", err)
	}
	if err := s.AuthorizeRegistryPush(ctx, owner, org.ID, "other-app"); err != nil {
		t.Fatalf("another app was limited: %v", err)
	}
}

package appdir

import (
	"context"
	"errors"
	"testing"
	"time"
)

// cred is a well-formed hosted session credential: hss_ and 64 hex digits.
func cred(name string) string { return "hss_" + hashKey(name) }

func newHostedSessionStore(t *testing.T) *Store {
	t.Helper()
	s := newTestStore(t)
	const m = "../../../infra/migrations/"
	if err := s.Migrate(context.Background(), m+"0010_app_organizations.sql", m+"0018_app_hosted_identity.sql",
		m+"0026_app_cli_auth.sql", m+"0055_cli_session_lifetime.sql", m+"0057_hosted_session_revocation.sql", m+"0058_cli_device_sign_in.sql"); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return s
}

// signIn issues one hosted session for a provider identity, as the OIDC callback or the CLI
// code exchange does, and returns its credential and internal subject.
func signIn(t *testing.T, s *Store, provider, email, credential, kind, label string) string {
	t.Helper()
	ctx := context.Background()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	id, err := updateHostedIdentity(ctx, tx, "https://idp.test", provider, email)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := issueHostedSession(ctx, tx, id, credential, kind, label); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestPgPeopleListAndRevokeOnlyTheirOwnHostedSessions(t *testing.T) {
	s := newHostedSessionStore(t)
	ctx := context.Background()
	pilot := signIn(t, s, "pilot", "pilot@example.test", cred("hss_pilot_cli"), SessionCLI, "work laptop")
	signIn(t, s, "pilot", "pilot@example.test", cred("hss_pilot_browser"), SessionBrowser, "")
	signIn(t, s, "pilot", "pilot@example.test", cred("hss_pilot_old"), SessionCLI, "darwin/arm64")
	other := signIn(t, s, "other", "other@example.test", cred("hss_other"), SessionCLI, "")
	if pilot == other {
		t.Fatal("two provider subjects share an internal subject")
	}
	if _, err := s.pool.Exec(ctx, `UPDATE app_hosted_human_sessions SET expires_at=clock_timestamp()-interval '1 second' WHERE token_hash=$1`, hashKey(cred("hss_pilot_old"))); err != nil {
		t.Fatal(err)
	}
	list, err := s.ListHostedSessions(ctx, cred("hss_pilot_cli"))
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("listed %d sessions, want the two live ones of the caller: %+v", len(list), list)
	}
	var cli, browser HostedSessionInfo
	for _, info := range list {
		if !ValidHostedSessionID(info.ID) || info.LastUsedAt == nil || info.ExpiresAt.Before(time.Now()) {
			t.Fatalf("session %+v", info)
		}
		if info.Kind == SessionCLI {
			cli = info
		} else {
			browser = info
		}
	}
	if !cli.Current || cli.Label != "work laptop" || cli.AbsoluteExpiresAt == nil || browser.Current || browser.Label != "" || browser.AbsoluteExpiresAt != nil {
		t.Fatalf("cli %+v browser %+v", cli, browser)
	}
	// Someone else's session, an unknown ID and a malformed one all look the same.
	theirs, err := s.ListHostedSessions(ctx, cred("hss_other"))
	if err != nil || len(theirs) != 1 {
		t.Fatalf("other's list %+v %v", theirs, err)
	}
	for _, id := range []string{theirs[0].ID, "hs_000000000000000000000000", "hs_zz", "'; DROP TABLE x; --"} {
		if _, err := s.RevokeOwnHostedSession(ctx, cred("hss_pilot_cli"), id); !errors.Is(err, ErrNotFound) {
			t.Fatalf("revoke %q: %v", id, err)
		}
	}
	if _, err := s.HostedSession(ctx, cred("hss_other")); err != nil {
		t.Fatalf("another person's session was touched: %v", err)
	}
	current, err := s.RevokeOwnHostedSession(ctx, cred("hss_pilot_cli"), browser.ID)
	if err != nil || current {
		t.Fatalf("revoke own browser session: %v current=%v", err, current)
	}
	if _, err := s.HostedSession(ctx, cred("hss_pilot_browser")); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("revoked session still resolves: %v", err)
	}
	// Ending the session making the request says so.
	if current, err := s.RevokeOwnHostedSession(ctx, cred("hss_pilot_cli"), cli.ID); err != nil || !current {
		t.Fatalf("revoke current: %v current=%v", err, current)
	}
	if _, err := s.ListHostedSessions(ctx, cred("hss_pilot_cli")); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("revoked credential still lists: %v", err)
	}
	if _, err := s.ListHostedSessions(ctx, "cli_not_hosted"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("non-hosted credential: %v", err)
	}
}

func TestPgRevokeOtherSessionsKeepsTheCaller(t *testing.T) {
	s := newHostedSessionStore(t)
	ctx := context.Background()
	signIn(t, s, "pilot", "pilot@example.test", cred("hss_a"), SessionCLI, "")
	signIn(t, s, "pilot", "pilot@example.test", cred("hss_b"), SessionCLI, "")
	signIn(t, s, "pilot", "pilot@example.test", cred("hss_c"), SessionBrowser, "")
	signIn(t, s, "other", "other@example.test", cred("hss_other"), SessionCLI, "")
	n, err := s.RevokeOtherHostedSessions(ctx, cred("hss_a"))
	if err != nil || n != 2 {
		t.Fatalf("revoked %d %v", n, err)
	}
	for credential, live := range map[string]bool{cred("hss_a"): true, cred("hss_b"): false, cred("hss_c"): false, cred("hss_other"): true} {
		_, err := s.HostedSession(ctx, credential)
		if (err == nil) != live {
			t.Fatalf("%s live=%v err=%v", credential, live, err)
		}
	}
}

func TestPgOperatorRevokesEverySessionOfAnIdentity(t *testing.T) {
	s := newHostedSessionStore(t)
	ctx := context.Background()
	first := signIn(t, s, "pilot", "pilot@example.test", cred("hss_1"), SessionCLI, "")
	signIn(t, s, "pilot", "pilot@example.test", cred("hss_2"), SessionBrowser, "")
	// The same email at another provider subject is a second identity.
	second := signIn(t, s, "pilot-2", "Pilot@Example.test", cred("hss_3"), SessionCLI, "")
	signIn(t, s, "other", "other@example.test", cred("hss_other"), SessionCLI, "")
	byEmail, err := s.RevokeSubjectHostedSessions(ctx, "", " PILOT@example.test ")
	if err != nil || byEmail.Revoked != 3 || len(byEmail.Subjects) != 2 {
		t.Fatalf("by email %+v %v", byEmail, err)
	}
	if !(byEmail.Subjects[0] == first || byEmail.Subjects[1] == first) || !(byEmail.Subjects[0] == second || byEmail.Subjects[1] == second) {
		t.Fatalf("subjects %v, want %s and %s", byEmail.Subjects, first, second)
	}
	if _, err := s.HostedSession(ctx, cred("hss_other")); err != nil {
		t.Fatalf("another identity was revoked: %v", err)
	}
	signIn(t, s, "pilot", "pilot@example.test", cred("hss_4"), SessionCLI, "")
	bySubject, err := s.RevokeSubjectHostedSessions(ctx, first, "")
	if err != nil || bySubject.Revoked != 1 || len(bySubject.Subjects) != 1 {
		t.Fatalf("by subject %+v %v", bySubject, err)
	}
	// An identity with nothing to revoke is still found; an unknown one is not.
	if again, err := s.RevokeSubjectHostedSessions(ctx, first, ""); err != nil || again.Revoked != 0 {
		t.Fatalf("again %+v %v", again, err)
	}
	if _, err := s.RevokeSubjectHostedSessions(ctx, "oid_unknown", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown subject: %v", err)
	}
	if _, err := s.RevokeSubjectHostedSessions(ctx, first, "pilot@example.test"); err == nil {
		t.Fatal("both subject and email accepted")
	}
	if _, err := s.RevokeSubjectHostedSessions(ctx, "", ""); err == nil {
		t.Fatal("neither subject nor email accepted")
	}
}

func TestPgSessionLabelsAndRenewalAreRecorded(t *testing.T) {
	s := newHostedSessionStore(t)
	ctx := context.Background()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	id, err := updateHostedIdentity(ctx, tx, "https://idp.test", "pilot", "pilot@example.test")
	if err != nil {
		t.Fatal(err)
	}
	for _, label := range []string{"has\nnewline", "has;semicolon", string(make([]byte, 65))} {
		if _, err := issueHostedSession(ctx, tx, id, cred("hss_bad"), SessionCLI, label); !errors.Is(err, ErrInvalidSessionLabel) {
			t.Fatalf("label %q: %v", label, err)
		}
	}
	_ = tx.Rollback(ctx)
	signIn(t, s, "pilot", "pilot@example.test", cred("hss_renew"), SessionCLI, "linux/amd64")
	// An old renewal is brought forward when the session is used.
	if _, err := s.pool.Exec(ctx, `UPDATE app_hosted_human_sessions SET last_used_at=clock_timestamp()-interval '3 days',
  expires_at=clock_timestamp()+interval '11 days' WHERE token_hash=$1`, hashKey(cred("hss_renew"))); err != nil {
		t.Fatal(err)
	}
	if _, err := s.HostedSession(ctx, cred("hss_renew")); err != nil {
		t.Fatal(err)
	}
	list, err := s.ListHostedSessions(ctx, cred("hss_renew"))
	if err != nil || len(list) != 1 || list[0].LastUsedAt == nil || time.Since(*list[0].LastUsedAt) > time.Minute || list[0].Label != "linux/amd64" {
		t.Fatalf("after use: %+v %v", list, err)
	}
	if !ValidSessionLabel("darwin/arm64") || !ValidSessionLabel("Work Laptop 2.0") || ValidSessionLabel("") {
		t.Fatal("label rules")
	}
}

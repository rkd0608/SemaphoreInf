package appdir

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

const deviceScope = "scope-a"

// deviceCode is a well-formed secret polling code.
func deviceCode(name string) string { return "dc_" + hashKey(name) }

func pollAt(t *testing.T, s *Store, code string, ago time.Duration) {
	t.Helper()
	if _, err := s.pool.Exec(context.Background(), `UPDATE app_cli_device_logins SET last_poll_at=clock_timestamp()-make_interval(secs => $2::float8) WHERE device_hash=$1`,
		hashKey(code), ago.Seconds()); err != nil {
		t.Fatal(err)
	}
}

func TestUserCodesAreUnambiguousAndForgiving(t *testing.T) {
	seen := map[string]bool{}
	for range 200 {
		code, err := NewUserCode()
		if err != nil || len(code) != 8 || strings.ContainsAny(code, "AEIOU01258BSZLO") {
			t.Fatalf("code %q %v", code, err)
		}
		seen[code] = true
	}
	if len(seen) < 199 {
		t.Fatalf("only %d distinct codes in 200", len(seen))
	}
	for typed, want := range map[string]string{"hjkd-qwpt": "HJKDQWPT", " HJKD QWPT ": "HJKDQWPT", "HJKDQWPT": "HJKDQWPT"} {
		if got, ok := NormalizeUserCode(typed); !ok || got != want {
			t.Fatalf("%q -> %q %v", typed, got, ok)
		}
	}
	for _, bad := range []string{"", "HJKD-QWP", "HJKD-QWPTX", "HJKD-QWP0", "'; drop"} {
		if _, ok := NormalizeUserCode(bad); ok {
			t.Fatalf("accepted %q", bad)
		}
	}
	if FormatUserCode("HJKDQWPT") != "HJKD-QWPT" {
		t.Fatal("format")
	}
}

func TestPgDeviceSignInIssuesOneSessionToTheApprover(t *testing.T) {
	s := newHostedSessionStore(t)
	ctx := context.Background()
	approver := signIn(t, s, "pilot", "pilot@example.test", cred("browser"), SessionBrowser, "")
	code, user := deviceCode("laptop"), "HJKDQWPT"
	if _, err := s.StartDeviceLogin(ctx, deviceScope, code, user, "work laptop"); err != nil {
		t.Fatal(err)
	}
	// The same user code cannot be live twice.
	if _, err := s.StartDeviceLogin(ctx, deviceScope, deviceCode("other"), user, ""); !errors.Is(err, ErrDeviceCodeTaken) {
		t.Fatalf("duplicate code: %v", err)
	}
	if _, err := s.StartDeviceLogin(ctx, deviceScope, deviceCode("bad-label"), "CDFGHJKM", "bad;label"); !errors.Is(err, ErrInvalidSessionLabel) {
		t.Fatalf("bad label: %v", err)
	}
	if poll, err := s.PollDeviceLogin(ctx, deviceScope, code, cred("cli-1")); err != nil || poll.Status != DevicePending {
		t.Fatalf("first poll %+v %v", poll, err)
	}
	// Polling again at once is slowed and does not count.
	if poll, _ := s.PollDeviceLogin(ctx, deviceScope, code, cred("cli-1")); poll.Status != DeviceSlowDown {
		t.Fatalf("fast poll %+v", poll)
	}
	// Only a signed-in person sees or decides the request; the code is forgiving to type.
	if _, err := s.PendingDeviceLogin(ctx, deviceScope, cred("nobody"), "hjkd-qwpt"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("anonymous view: %v", err)
	}
	if err := s.DecideDeviceLogin(ctx, deviceScope, cred("nobody"), user, true); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("anonymous decision: %v", err)
	}
	pending, err := s.PendingDeviceLogin(ctx, deviceScope, cred("browser"), "hjkd-qwpt")
	if err != nil || pending.UserCode != "HJKD-QWPT" || pending.Label != "work laptop" || !pending.ExpiresAt.After(time.Now()) {
		t.Fatalf("pending %+v %v", pending, err)
	}
	// Another deployment's scope never sees it.
	if _, err := s.PendingDeviceLogin(ctx, "scope-b", cred("browser"), user); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other scope: %v", err)
	}
	if err := s.DecideDeviceLogin(ctx, deviceScope, cred("browser"), "HJKD-QWPT", true); err != nil {
		t.Fatal(err)
	}
	// Decided once.
	if err := s.DecideDeviceLogin(ctx, deviceScope, cred("browser"), user, false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second decision: %v", err)
	}
	if _, err := s.PendingDeviceLogin(ctx, deviceScope, cred("browser"), user); !errors.Is(err, ErrNotFound) {
		t.Fatalf("decided request still pending: %v", err)
	}
	pollAt(t, s, code, time.Minute)
	poll, err := s.PollDeviceLogin(ctx, deviceScope, code, cred("cli-1"))
	if err != nil || poll.Status != DeviceApproved || !poll.ExpiresAt.After(time.Now().Add(13*24*time.Hour)) {
		t.Fatalf("approved poll %+v %v", poll, err)
	}
	identity, err := s.HostedSession(ctx, cred("cli-1"))
	if err != nil || identity.Subject != approver {
		t.Fatalf("issued session %+v %v", identity, err)
	}
	list, err := s.ListHostedSessions(ctx, cred("cli-1"))
	if err != nil || len(list) != 2 {
		t.Fatalf("sessions %+v %v", list, err)
	}
	labelled := false
	for _, info := range list {
		labelled = labelled || (info.Current && info.Kind == SessionCLI && info.Label == "work laptop")
	}
	if !labelled {
		t.Fatalf("CLI session not labelled: %+v", list)
	}
	// Redeemed once: a replayed polling code issues nothing.
	pollAt(t, s, code, time.Minute)
	if poll, _ := s.PollDeviceLogin(ctx, deviceScope, code, cred("cli-2")); poll.Status != DeviceExpired {
		t.Fatalf("replay %+v", poll)
	}
	if _, err := s.HostedSession(ctx, cred("cli-2")); !errors.Is(err, ErrUnauthorized) {
		t.Fatal("a replayed code issued a session")
	}
	if poll, _ := s.PollDeviceLogin(ctx, deviceScope, deviceCode("never-issued"), cred("cli-3")); poll.Status != DeviceExpired {
		t.Fatalf("unknown code %+v", poll)
	}
}

func TestPgDeviceSignInDeniedAndExpired(t *testing.T) {
	s := newHostedSessionStore(t)
	ctx := context.Background()
	signIn(t, s, "pilot", "pilot@example.test", cred("browser"), SessionBrowser, "")
	denied := deviceCode("denied")
	if _, err := s.StartDeviceLogin(ctx, deviceScope, denied, "CDFGHJKM", ""); err != nil {
		t.Fatal(err)
	}
	if err := s.DecideDeviceLogin(ctx, deviceScope, cred("browser"), "CDFG-HJKM", false); err != nil {
		t.Fatal(err)
	}
	if poll, _ := s.PollDeviceLogin(ctx, deviceScope, denied, cred("cli-d")); poll.Status != DeviceDenied {
		t.Fatalf("denied %+v", poll)
	}
	pollAt(t, s, denied, time.Minute)
	if poll, _ := s.PollDeviceLogin(ctx, deviceScope, denied, cred("cli-d")); poll.Status != DeviceExpired {
		t.Fatalf("denied, polled again %+v", poll)
	}
	late := deviceCode("late")
	if _, err := s.StartDeviceLogin(ctx, deviceScope, late, "NPQRTVWX", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE app_cli_device_logins SET expires_at=clock_timestamp()-interval '1 second' WHERE device_hash=$1`, hashKey(late)); err != nil {
		t.Fatal(err)
	}
	if err := s.DecideDeviceLogin(ctx, deviceScope, cred("browser"), "NPQRTVWX", true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("approved after expiry: %v", err)
	}
	if poll, _ := s.PollDeviceLogin(ctx, deviceScope, late, cred("cli-l")); poll.Status != DeviceExpired {
		t.Fatalf("expired %+v", poll)
	}
	// An approval just before expiry is redeemable for a minute, not longer.
	grace := deviceCode("grace")
	if _, err := s.StartDeviceLogin(ctx, deviceScope, grace, "YXWVTRQP", ""); err != nil {
		t.Fatal(err)
	}
	if err := s.DecideDeviceLogin(ctx, deviceScope, cred("browser"), "YXWVTRQP", true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE app_cli_device_logins SET expires_at=clock_timestamp()-interval '2 minutes' WHERE device_hash=$1`, hashKey(grace)); err != nil {
		t.Fatal(err)
	}
	if poll, _ := s.PollDeviceLogin(ctx, deviceScope, grace, cred("cli-g")); poll.Status != DeviceExpired {
		t.Fatalf("stale approval %+v", poll)
	}
	// The expired code's user code is free again only after cleanup; a new request still works.
	if _, err := s.StartDeviceLogin(ctx, deviceScope, deviceCode("fresh"), "MNPQRTVW", ""); err != nil {
		t.Fatal(err)
	}
}

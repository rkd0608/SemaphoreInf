package appdir

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestPgOperatorCutoffInvalidatesCachedDeviceAndPKCEApprovals(t *testing.T) {
	s := newHostedSessionStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	subject := signIn(t, s, "cutoff", "cutoff@example.test", cred("cutoff-browser"), SessionBrowser, "")
	if err := s.Migrate(ctx, "../../../infra/migrations/0019_app_organization_archive.sql", "../../../infra/migrations/0021_app_service_key_rotation_audit.sql"); err != nil {
		t.Fatal(err)
	}
	org, err := s.CreateHostedOrganization(ctx, cred("cutoff-browser"), "cutoff-org", "https://idp.test", nil, true)
	if err != nil {
		t.Fatal(err)
	}
	_ = org
	if _, err := s.StartDeviceLogin(ctx, deviceScope, deviceCode("cutoff"), "CDFGHJKM", ""); err != nil {
		t.Fatal(err)
	}
	if err := s.DecideDeviceLogin(ctx, deviceScope, cred("cutoff-browser"), "CDFGHJKM", true); err != nil {
		t.Fatal(err)
	}
	cli := CLILogin{RedirectURI: "http://127.0.0.1:8765/callback", Challenge: "challenge"}
	if err := s.IssueCLILoginCode(ctx, deviceScope, "cutoff-code", cli, "https://idp.test", "cutoff", "cutoff@example.test"); err != nil {
		t.Fatal(err)
	}
	other := signIn(t, s, "other-cutoff", "other@example.test", cred("cutoff-other"), SessionBrowser, "")
	if _, err := s.RevokeSubjectHostedSessions(ctx, subject, ""); err != nil {
		t.Fatal(err)
	}
	if poll, err := s.PollDeviceLogin(ctx, deviceScope, deviceCode("cutoff"), cred("cutoff-device-issued")); err != nil || poll.Status != DeviceExpired {
		t.Fatalf("cached device approval survived cutoff: %+v %v", poll, err)
	}
	if _, err := s.ExchangeCLILoginCode(ctx, deviceScope, "cutoff-code", cli.RedirectURI, cli.Challenge, cred("cutoff-code-issued"), ""); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("cached PKCE approval survived cutoff: %v", err)
	}
	for _, credential := range []string{cred("cutoff-browser"), cred("cutoff-device-issued"), cred("cutoff-code-issued")} {
		if _, err := s.Organizations(ctx, credential); !errors.Is(err, ErrUnauthorized) {
			t.Fatalf("cutoff credential retained organization access: %v", err)
		}
	}
	if identity, err := s.HostedSession(ctx, cred("cutoff-other")); err != nil || identity.Subject != other {
		t.Fatalf("foreign subject affected: %+v %v", identity, err)
	}
	// Fresh provider authentication remains an allowed new sign-in after cutoff.
	signIn(t, s, "cutoff", "cutoff@example.test", cred("cutoff-fresh"), SessionBrowser, "")
	if _, err := s.Organizations(ctx, cred("cutoff-fresh")); err != nil {
		t.Fatalf("fresh authentication refused: %v", err)
	}
}

func TestPgOperatorCutoffRacingCachedRedemptionLeavesNoUsableSession(t *testing.T) {
	for _, kind := range []string{"device", "pkce"} {
		t.Run(kind, func(t *testing.T) {
			s := newHostedSessionStore(t)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			subject := signIn(t, s, "race-cutoff", "race@example.test", cred("race-browser"), SessionBrowser, "")
			cli := CLILogin{RedirectURI: "http://127.0.0.1:8765/callback", Challenge: "challenge"}
			if kind == "device" {
				if _, err := s.StartDeviceLogin(ctx, deviceScope, deviceCode("race-cutoff"), "CDFGHJKM", ""); err != nil {
					t.Fatal(err)
				}
				if err := s.DecideDeviceLogin(ctx, deviceScope, cred("race-browser"), "CDFGHJKM", true); err != nil {
					t.Fatal(err)
				}
			} else if err := s.IssueCLILoginCode(ctx, deviceScope, "race-code", cli, "https://idp.test", "race-cutoff", "race@example.test"); err != nil {
				t.Fatal(err)
			}
			start := make(chan struct{})
			done := make(chan error, 2)
			go func() { <-start; _, err := s.RevokeSubjectHostedSessions(ctx, subject, ""); done <- err }()
			go func() {
				<-start
				if kind == "device" {
					_, err := s.PollDeviceLogin(ctx, deviceScope, deviceCode("race-cutoff"), cred("race-issued"))
					done <- err
				} else {
					_, err := s.ExchangeCLILoginCode(ctx, deviceScope, "race-code", cli.RedirectURI, cli.Challenge, cred("race-issued"), "")
					if errors.Is(err, ErrUnauthorized) {
						err = nil
					}
					done <- err
				}
			}()
			close(start)
			for range 2 {
				if err := <-done; err != nil {
					t.Fatal(err)
				}
			}
			if _, err := s.HostedSession(ctx, cred("race-issued")); !errors.Is(err, ErrUnauthorized) {
				t.Fatalf("racing redemption restored access: %v", err)
			}
		})
	}
}

func TestPgOperatorCutoffRejectsCachedPKCECode(t *testing.T) {
	s := newHostedSessionStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := s.Migrate(ctx, "../../../infra/migrations/0019_app_organization_archive.sql", "../../../infra/migrations/0021_app_service_key_rotation_audit.sql"); err != nil {
		t.Fatal(err)
	}
	subject := signIn(t, s, "pkce-cutoff", "pkce@example.test", cred("pkce-browser"), SessionBrowser, "")
	if _, err := s.CreateHostedOrganization(ctx, cred("pkce-browser"), "pkce-org", "https://idp.test", nil, true); err != nil {
		t.Fatal(err)
	}
	cli := CLILogin{RedirectURI: "http://127.0.0.1:8765/callback", Challenge: "pkce-challenge"}
	if err := s.IssueCLILoginCode(ctx, deviceScope, "pkce-code", cli, "https://idp.test", "pkce-cutoff", "pkce@example.test"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RevokeSubjectHostedSessions(ctx, subject, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ExchangeCLILoginCode(ctx, deviceScope, "pkce-code", cli.RedirectURI, cli.Challenge, cred("pkce-issued"), ""); !errors.Is(err, ErrUnauthorized) {
		if rows, accessErr := s.Organizations(ctx, cred("pkce-issued")); accessErr == nil && len(rows) > 0 {
			t.Fatal("cached PKCE code restored protected organization access after committed operator cutoff")
		}
		t.Fatalf("cached code survived cutoff: %v", err)
	}
}

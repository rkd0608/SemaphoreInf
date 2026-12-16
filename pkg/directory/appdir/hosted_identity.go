package appdir

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type HostedIdentity struct {
	Subject string `json:"subject"`
	Email   string `json:"email"`
}

type CLILogin struct {
	RedirectURI string
	State       string
	Challenge   string
	// ReturnPath is the same-origin console page a browser sign-in returns to (ADR-098).
	ReturnPath string
}

func (s *Store) StartOIDCLogin(ctx context.Context, scope, state, browser, verifier, nonce string, cli CLILogin) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "DELETE FROM app_oidc_logins WHERE expires_at<=clock_timestamp()"); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "DELETE FROM app_hosted_human_sessions WHERE expires_at<=clock_timestamp()"); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "DELETE FROM app_cli_login_codes WHERE expires_at<=clock_timestamp()"); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
INSERT INTO app_oidc_logins (state_hash,browser_hash,client_scope,verifier,nonce,expires_at,cli_redirect,cli_state,cli_challenge,return_path)
VALUES ($1,$2,$3,$4,$5,clock_timestamp()+interval '5 minutes',$6,$7,$8,$9)`,
		hashKey(state), hashKey(browser), scope, verifier, nonce, cli.RedirectURI, cli.State, cli.Challenge, cli.ReturnPath); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ConsumeOIDCLogin checks the browser binding and removes the attempt before exchanging its code.
func (s *Store) ConsumeOIDCLogin(ctx context.Context, scope, state, browser string) (verifier, nonce string, cli CLILogin, err error) {
	err = s.pool.QueryRow(ctx, `
DELETE FROM app_oidc_logins WHERE state_hash=$1 AND browser_hash=$2 AND client_scope=$3
AND expires_at>clock_timestamp() RETURNING verifier,nonce,cli_redirect,cli_state,cli_challenge,return_path`,
		hashKey(state), hashKey(browser), scope).Scan(&verifier, &nonce, &cli.RedirectURI, &cli.State, &cli.Challenge, &cli.ReturnPath)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrUnauthorized
	}
	return verifier, nonce, cli, err
}

func (s *Store) IssueCLILoginCode(ctx context.Context, scope, code string, cli CLILogin, issuer, subject, email string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	id, err := updateHostedIdentity(ctx, tx, issuer, subject, email)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
INSERT INTO app_cli_login_codes (code_hash,client_scope,redirect_uri,challenge,subject,expires_at)
VALUES ($1,$2,$3,$4,$5,clock_timestamp()+interval '60 seconds')`,
		hashKey(code), scope, cli.RedirectURI, cli.Challenge, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ExchangeCLILoginCode consumes the code and issues a session in the same transaction.
// label is the CLI's device label (ADR-097); it must pass ValidSessionLabel.
func (s *Store) ExchangeCLILoginCode(ctx context.Context, scope, code, redirect, challenge, credential, label string) (time.Time, error) {
	var expires time.Time
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return expires, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var id string
	// Match without locking the code first: operator cutoff takes identity then code.
	err = tx.QueryRow(ctx, `SELECT subject FROM app_cli_login_codes WHERE code_hash=$1 AND client_scope=$2 AND redirect_uri=$3 AND challenge=$4 AND expires_at>clock_timestamp()`, hashKey(code), scope, redirect, challenge).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return expires, ErrUnauthorized
	}
	if err != nil {
		return expires, err
	}
	if err := lockHostedIssuance(ctx, tx, id); err != nil {
		return expires, err
	}
	var consumed string
	err = tx.QueryRow(ctx, `DELETE FROM app_cli_login_codes WHERE code_hash=$1 AND client_scope=$2 AND redirect_uri=$3 AND challenge=$4 AND subject=$5 AND expires_at>clock_timestamp() RETURNING subject`, hashKey(code), scope, redirect, challenge, id).Scan(&consumed)
	if errors.Is(err, pgx.ErrNoRows) {
		return expires, ErrUnauthorized
	}
	if err != nil {
		return expires, err
	}
	expires, err = issueHostedSession(ctx, tx, id, credential, SessionCLI, label)
	if err != nil {
		return expires, err
	}
	return expires, tx.Commit(ctx)
}

// IssueHostedIdentity accepts verified provider claims from the OIDC callback only.
func (s *Store) IssueHostedIdentity(ctx context.Context, issuer, subject, email, credential string) (time.Time, error) {
	var expires time.Time
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return expires, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	id, err := updateHostedIdentity(ctx, tx, issuer, subject, email)
	if err != nil {
		return expires, err
	}
	expires, err = issueHostedSession(ctx, tx, id, credential, SessionBrowser, "")
	if err != nil {
		return expires, err
	}
	return expires, tx.Commit(ctx)
}

// Membership uses an internal subject, even if a local identity has the same email.
func updateHostedIdentity(ctx context.Context, tx pgx.Tx, issuer, subject, email string) (string, error) {
	if issuer == "" || subject == "" || email == "" {
		return "", ErrUnauthorized
	}
	var id string
	err := tx.QueryRow(ctx, `
INSERT INTO app_local_identities (subject,email,oidc_issuer,oidc_subject) VALUES ($1,$2,$3,$4)
ON CONFLICT (oidc_issuer,oidc_subject) DO UPDATE SET email=EXCLUDED.email
RETURNING subject`, newOrgID("oid_"), email, issuer, subject).Scan(&id)
	return id, err
}

// Hosted session lifetimes (ADR-092). A browser session is a 30-minute cookie; the identity
// provider's own session signs the person in again. A CLI session renews while it is used, up
// to an absolute cap, so a person signs in again only after idling or every 90 days.
const (
	SessionBrowser = "browser"
	SessionCLI     = "cli"
	// CLIIdle is how long an unused CLI session lasts; CLIAbsolute bounds it from sign-in.
	CLIIdle     = 14 * 24 * time.Hour
	CLIAbsolute = 90 * 24 * time.Hour
	// cliRenewAfter limits renewal writes to one per session per hour.
	cliRenewAfter = time.Hour
)

// pgInterval renders a duration as a Postgres interval.
func pgInterval(d time.Duration) string { return fmt.Sprintf("%d seconds", int64(d/time.Second)) }

func issueHostedSession(ctx context.Context, tx pgx.Tx, id, credential, kind, label string) (time.Time, error) {
	var expires time.Time
	if !strings.HasPrefix(credential, "hss_") {
		return expires, ErrUnauthorized
	}
	if label != "" && !ValidSessionLabel(label) {
		return expires, ErrInvalidSessionLabel
	}
	idle, absolute := 30*time.Minute, any(nil)
	switch kind {
	case SessionBrowser:
	case SessionCLI:
		idle, absolute = CLIIdle, pgInterval(CLIAbsolute)
	default:
		return expires, fmt.Errorf("unknown hosted session kind %q", kind)
	}
	err := tx.QueryRow(ctx, `
INSERT INTO app_hosted_human_sessions (token_hash,subject,kind,expires_at,absolute_expires_at,label,last_used_at)
VALUES ($1,$2,$3,clock_timestamp()+$4::interval,clock_timestamp()+$5::interval,NULLIF($6,''),clock_timestamp()) RETURNING expires_at`,
		hashKey(credential), id, kind, pgInterval(idle), absolute, label).Scan(&expires)
	return expires, err
}

func (s *Store) HostedSession(ctx context.Context, credential string) (HostedIdentity, error) {
	if !strings.HasPrefix(credential, "hss_") {
		return HostedIdentity{}, ErrUnauthorized
	}
	actor, err := lookupOrgActor(ctx, s.pool, credential)
	return HostedIdentity{Subject: actor.id, Email: actor.email}, err
}

func (s *Store) RevokeHostedSession(ctx context.Context, credential string) error {
	_, err := s.pool.Exec(ctx, "DELETE FROM app_hosted_human_sessions WHERE token_hash=$1", hashKey(credential))
	return err
}

// lockHostedIssuance serializes cached approval redemption with operator cutoff.
// Always take this lock before a device/code row, matching fresh provider issuance.
func lockHostedIssuance(ctx context.Context, tx pgx.Tx, id string) error {
	var found string
	err := tx.QueryRow(ctx, `SELECT subject FROM app_local_identities WHERE subject=$1 FOR UPDATE`, id).Scan(&found)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrUnauthorized
	}
	return err
}

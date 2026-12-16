package appdir

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// ErrInvalidSessionLabel refuses a device label outside the ADR-097 form.
var ErrInvalidSessionLabel = errors.New("appdir: invalid session device label")

var (
	sessionLabelPattern = regexp.MustCompile(`^[A-Za-z0-9 ._/-]{1,64}$`)
	sessionIDPattern    = regexp.MustCompile(`^hs_[0-9a-f]{24}$`)
)

// ValidSessionLabel reports whether label is a storable device label (ADR-097).
func ValidSessionLabel(label string) bool { return sessionLabelPattern.MatchString(label) }

// ValidHostedSessionID reports whether id has the hs_ form ListHostedSessions returns.
func ValidHostedSessionID(id string) bool { return sessionIDPattern.MatchString(id) }

// hostedSessionID derives the public name of a session from its stored token hash. It cannot
// be turned back into the token.
const hostedSessionID = `'hs_'||left(token_hash,24)`

// HostedSessionInfo is one hosted session as its owner sees it.
type HostedSessionInfo struct {
	ID                string     `json:"id"`
	Kind              string     `json:"kind"`
	Label             string     `json:"label,omitempty"`
	IssuedAt          time.Time  `json:"issued_at"`
	LastUsedAt        *time.Time `json:"last_used_at,omitempty"`
	ExpiresAt         time.Time  `json:"expires_at"`
	AbsoluteExpiresAt *time.Time `json:"absolute_expires_at,omitempty"`
	Current           bool       `json:"current"`
}

// sessionSubject resolves the subject of a live hosted session credential.
func sessionSubject(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, credential string,
) (string, error) {
	if !strings.HasPrefix(credential, "hss_") {
		return "", ErrUnauthorized
	}
	var subject string
	err := q.QueryRow(ctx, `
SELECT subject FROM app_hosted_human_sessions WHERE token_hash=$1 AND expires_at>clock_timestamp()`,
		hashKey(credential)).Scan(&subject)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrUnauthorized
	}
	return subject, err
}

// ListHostedSessions lists the live hosted sessions of the credential's own subject, newest
// first, marking the one making the request.
func (s *Store) ListHostedSessions(ctx context.Context, credential string) ([]HostedSessionInfo, error) {
	subject, err := sessionSubject(ctx, s.pool, credential)
	if err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `
SELECT `+hostedSessionID+`, kind, COALESCE(label,''), issued_at, last_used_at, expires_at, absolute_expires_at, token_hash=$2
FROM app_hosted_human_sessions WHERE subject=$1 AND expires_at>clock_timestamp()
ORDER BY issued_at DESC, token_hash`, subject, hashKey(credential))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []HostedSessionInfo{}
	for rows.Next() {
		var info HostedSessionInfo
		if err := rows.Scan(&info.ID, &info.Kind, &info.Label, &info.IssuedAt, &info.LastUsedAt, &info.ExpiresAt, &info.AbsoluteExpiresAt, &info.Current); err != nil {
			return nil, err
		}
		out = append(out, info)
	}
	return out, rows.Err()
}

// RevokeOwnHostedSession ends one session of the credential's own subject. Another subject's
// session or an unknown ID is ErrNotFound, so IDs cannot be probed. It reports whether the
// session ended was the one making the request.
func (s *Store) RevokeOwnHostedSession(ctx context.Context, credential, id string) (bool, error) {
	if !ValidHostedSessionID(id) {
		return false, ErrNotFound
	}
	subject, err := sessionSubject(ctx, s.pool, credential)
	if err != nil {
		return false, err
	}
	var current bool
	err = s.pool.QueryRow(ctx, `
DELETE FROM app_hosted_human_sessions WHERE subject=$1 AND `+hostedSessionID+`=$2
RETURNING token_hash=$3`, subject, id, hashKey(credential)).Scan(&current)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrNotFound
	}
	return current, err
}

// RevokeOtherHostedSessions ends every session of the credential's subject except itself.
func (s *Store) RevokeOtherHostedSessions(ctx context.Context, credential string) (int, error) {
	subject, err := sessionSubject(ctx, s.pool, credential)
	if err != nil {
		return 0, err
	}
	tag, err := s.pool.Exec(ctx, `DELETE FROM app_hosted_human_sessions WHERE subject=$1 AND token_hash<>$2`, subject, hashKey(credential))
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}

// RevokedHostedSessions reports an operator revocation.
type RevokedHostedSessions struct {
	Subjects []string `json:"subjects"`
	Revoked  int      `json:"revoked"`
}

// RevokeSubjectHostedSessions ends every hosted session, browser and CLI, of one identity named
// by its internal subject, or of every identity with the email. Exactly one must be given. An
// unknown identity is ErrNotFound. Membership is unchanged.
func (s *Store) RevokeSubjectHostedSessions(ctx context.Context, subject, email string) (RevokedHostedSessions, error) {
	if (subject == "") == (email == "") {
		return RevokedHostedSessions{}, errors.New("appdir: name exactly one of subject or email")
	}
	where, arg := "subject=$1", subject
	if email != "" {
		where, arg = "lower(email)=lower($1)", strings.TrimSpace(email)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return RevokedHostedSessions{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, `SELECT subject FROM app_local_identities WHERE `+where+` ORDER BY subject FOR UPDATE`, arg)
	if err != nil {
		return RevokedHostedSessions{}, err
	}
	var result RevokedHostedSessions
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return RevokedHostedSessions{}, err
		}
		result.Subjects = append(result.Subjects, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return RevokedHostedSessions{}, err
	}
	if len(result.Subjects) == 0 {
		return RevokedHostedSessions{}, ErrNotFound
	}
	// Pending subject-bound approvals are cached authority too. Issuance holds
	// these same identity locks before touching code/device rows, so a redemption
	// either precedes cutoff (and its session is removed) or sees no usable approval.
	if _, err := tx.Exec(ctx, `DELETE FROM app_cli_login_codes WHERE subject=ANY($1)`, result.Subjects); err != nil {
		return RevokedHostedSessions{}, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM app_cli_device_logins WHERE subject=ANY($1) AND consumed_at IS NULL`, result.Subjects); err != nil {
		return RevokedHostedSessions{}, err
	}
	tag, err := tx.Exec(ctx, `DELETE FROM app_hosted_human_sessions WHERE subject=ANY($1)`, result.Subjects)
	if err != nil {
		return RevokedHostedSessions{}, err
	}
	result.Revoked = int(tag.RowsAffected())
	return result, tx.Commit(ctx)
}

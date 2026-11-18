package appdir

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// PlatformIntegrity counts what should be zero once load has ended and the platform has
// settled. It is the operator's read of the checks the load harness makes after every
// workload and fault, so they run the same way in every environment.
type PlatformIntegrity struct {
	// OpenSessions are sessions not yet ended.
	OpenSessions int64 `json:"open_sessions"`
	// HeldSlots are slots held on replicas that are not lost or removed.
	HeldSlots int64 `json:"held_slots"`
	// DuplicateLiveRefs are provider resources owned by more than one live allocation.
	DuplicateLiveRefs int64 `json:"duplicate_live_refs"`
}

// PlatformIntegrity reads the three counts in one snapshot.
func (s *Store) PlatformIntegrity(ctx context.Context) (PlatformIntegrity, error) {
	var out PlatformIntegrity
	err := s.pool.QueryRow(ctx, `
SELECT
  (SELECT count(*) FROM app_sessions WHERE state <> 'ended'),
  (SELECT COALESCE(sum(held), 0) FROM app_replicas WHERE state NOT IN ('lost', 'removed')),
  (SELECT count(*) FROM (
     SELECT provider_ref FROM app_allocations
     WHERE provider_ref IS NOT NULL AND state IN ('running', 'terminating')
     GROUP BY provider_ref HAVING count(*) > 1) d)`).Scan(&out.OpenSessions, &out.HeldSlots, &out.DuplicateLiveRefs)
	if err != nil {
		return PlatformIntegrity{}, fmt.Errorf("read platform integrity: %w", err)
	}
	return out, nil
}

// ErrStatementsUnavailable reports a database without pg_stat_statements loaded.
var ErrStatementsUnavailable = errors.New("pg_stat_statements is not loaded in this database")

// DatabaseStatement is one normalized statement with its cumulative execution time.
type DatabaseStatement struct {
	TotalMS float64 `json:"total_ms"`
	Calls   int64   `json:"calls"`
	MeanMS  float64 `json:"mean_ms"`
	MaxMS   float64 `json:"max_ms"`
	Query   string  `json:"query"`
}

// DatabaseStatements lists the platform database's statements with the most total execution
// time, query text cut to 160 characters. Normalized statements carry no literal values.
func (s *Store) DatabaseStatements(ctx context.Context, limit int) ([]DatabaseStatement, error) {
	if limit < 1 || limit > 50 {
		return nil, errors.New("statement limit must be from 1 to 50")
	}
	rows, err := s.pool.Query(ctx, `
SELECT round(total_exec_time::numeric, 1)::float8, calls, round(mean_exec_time::numeric, 3)::float8,
       round(max_exec_time::numeric, 1)::float8, left(regexp_replace(query, '\s+', ' ', 'g'), 160)
FROM pg_stat_statements WHERE dbid = (SELECT oid FROM pg_database WHERE datname = current_database())
ORDER BY total_exec_time DESC LIMIT $1`, limit)
	if err != nil {
		return nil, statementsError(err)
	}
	defer rows.Close()
	var out []DatabaseStatement
	for rows.Next() {
		var row DatabaseStatement
		if err := rows.Scan(&row.TotalMS, &row.Calls, &row.MeanMS, &row.MaxMS, &row.Query); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, statementsError(err)
	}
	if out == nil {
		out = []DatabaseStatement{}
	}
	return out, nil
}

// ResetDatabaseStatements starts statement statistics from zero, creating the extension if
// the library is loaded but the extension is not yet installed.
func (s *Store) ResetDatabaseStatements(ctx context.Context) error {
	if _, err := s.pool.Exec(ctx, "CREATE EXTENSION IF NOT EXISTS pg_stat_statements"); err != nil {
		return statementsError(err)
	}
	if _, err := s.pool.Exec(ctx, "SELECT pg_stat_statements_reset()"); err != nil {
		return statementsError(err)
	}
	return nil
}

func statementsError(err error) error {
	text := err.Error()
	if strings.Contains(text, "pg_stat_statements") &&
		(strings.Contains(text, "shared_preload_libraries") || strings.Contains(text, "does not exist")) {
		return ErrStatementsUnavailable
	}
	return fmt.Errorf("read database statements: %w", err)
}

package appcontrol

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"sync"
	"syscall"
)

// UsageLog is an idempotent local append journal. It must have a single writer.
// A damaged/partial journal refuses startup; it is never silently truncated.
type UsageLog struct {
	mu      sync.Mutex
	file    *os.File
	rows    map[string]Usage
	encoded map[string][]byte
	failed  bool
}
type UsageTotal struct {
	TenantID       string  `json:"tenant_id"`
	App            string  `json:"app"`
	Sessions       int     `json:"sessions"`
	SessionMinutes float64 `json:"session_minutes"`
}

func OpenUsageLog(path string) (*UsageLog, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = file.Close()
		return nil, errors.New("app usage log: another writer owns the journal")
	}
	log := &UsageLog{file: file, rows: map[string]Usage{}, encoded: map[string][]byte{}}
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 4096), 65536)
	for scanner.Scan() {
		var row Usage
		if err := json.Unmarshal(scanner.Bytes(), &row); err != nil {
			_ = file.Close()
			return nil, fmt.Errorf("app usage log: invalid journal: %w", err)
		}
		encoded, err := encodeUsage(row)
		if err != nil {
			_ = file.Close()
			return nil, err
		}
		if previous, ok := log.encoded[row.SessionID]; ok && !bytes.Equal(previous, encoded) {
			_ = file.Close()
			return nil, errors.New("app usage log: conflicting duplicate session")
		}
		log.rows[row.SessionID] = row
		log.encoded[row.SessionID] = encoded
	}
	if err := scanner.Err(); err != nil {
		_ = file.Close()
		return nil, err
	}
	// Scanner accepts an unterminated final line; appending after it would corrupt the journal.
	if info, err := file.Stat(); err != nil {
		_ = file.Close()
		return nil, err
	} else if info.Size() > 0 {
		var tail [1]byte
		if _, err := file.ReadAt(tail[:], info.Size()-1); err != nil || tail[0] != '\n' {
			_ = file.Close()
			return nil, errors.New("app usage log: incomplete final record")
		}
	}
	return log, nil
}

func encodeUsage(row Usage) ([]byte, error) {
	if row.SessionID == "" || row.TenantID == "" || row.App == "" || row.ReplicaID == "" || row.StartedAt.IsZero() || row.EndedAt.Before(row.StartedAt) || row.SessionMinutes < 0 || row.Reason == "" {
		return nil, errors.New("app usage log: invalid record")
	}
	return json.Marshal(row)
}

func (l *UsageLog) Record(ctx context.Context, row Usage) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if l.failed {
		return errors.New("app usage log: prior write unconfirmed")
	}
	encoded, err := encodeUsage(row)
	if err != nil {
		return err
	}
	if previous, ok := l.encoded[row.SessionID]; ok {
		if !bytes.Equal(previous, encoded) {
			return errors.New("app usage log: conflicting duplicate session")
		}
		return nil
	}
	if _, err := l.file.Write(append(encoded, '\n')); err != nil {
		l.failed = true
		return err
	}
	if err := l.file.Sync(); err != nil {
		l.failed = true
		return err
	}
	l.rows[row.SessionID] = row
	l.encoded[row.SessionID] = encoded
	return nil
}

func (l *UsageLog) Totals() []UsageTotal {
	l.mu.Lock()
	defer l.mu.Unlock()
	totals := map[string]UsageTotal{}
	for _, row := range l.rows {
		key := row.TenantID + "\x00" + row.App
		t := totals[key]
		t.TenantID = row.TenantID
		t.App = row.App
		t.Sessions++
		t.SessionMinutes += row.SessionMinutes
		totals[key] = t
	}
	keys := make([]string, 0, len(totals))
	for key := range totals {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	result := make([]UsageTotal, 0, len(keys))
	for _, key := range keys {
		result = append(result, totals[key])
	}
	return result
}
func (l *UsageLog) Close() error { l.mu.Lock(); defer l.mu.Unlock(); return l.file.Close() }

package appapi

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// A prepared worker agent's own WARN and ERROR lines (appdir.AgentLogBatch) reach the API's log,
// so operators find them with semafore_deploy.py logs --id <allocation ID>, and their
// customer-safe part reaches the app's platform log lines.

const (
	// agentLogLinesPerMinute bounds what one allocation writes to the API's log.
	agentLogLinesPerMinute = 120
	agentLogLimiterEntries = 4096
)

// agentLogLimiter counts one fixed minute of lines per allocation and remembers the last batch
// number per allocation epoch, so a retried batch is not written to the log twice.
type agentLogLimiter struct {
	mu      sync.Mutex
	windows map[string]*agentLogWindow
}

type agentLogWindow struct {
	start   time.Time
	lines   int
	lastSeq int64
}

// admit returns how many of n lines of batch seq may be logged now, and whether seq was
// already seen (a retry, logged before).
func (l *agentLogLimiter) admit(key string, seq int64, n int, now time.Time) (int, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.windows == nil {
		l.windows = map[string]*agentLogWindow{}
	}
	w := l.windows[key]
	if w == nil {
		if len(l.windows) >= agentLogLimiterEntries {
			for k, old := range l.windows {
				if now.Sub(old.start) > 10*time.Minute {
					delete(l.windows, k)
				}
			}
		}
		if len(l.windows) >= agentLogLimiterEntries {
			return 0, false
		}
		w = &agentLogWindow{start: now}
		l.windows[key] = w
	}
	if seq <= w.lastSeq {
		return 0, true
	}
	w.lastSeq = seq
	if now.Sub(w.start) >= time.Minute {
		w.start, w.lines = now, 0
	}
	room := max(agentLogLinesPerMinute-w.lines, 0)
	admitted := min(n, room)
	w.lines += admitted
	return admitted, false
}

// putAgentLog writes an agent's lines to the API log (bounded per allocation) and stores their
// customer-safe part through the allocation's directory.
func (s *Server) putAgentLog(ctx context.Context, d appdir.AgentLogDirectory, m appdir.Member, raw *appdir.AgentLogBatch) error {
	if raw == nil {
		return fmt.Errorf("%w: agent_log required", appdir.ErrInvalid)
	}
	b, err := appdir.CleanAgentLogBatch(*raw)
	if err != nil {
		return err
	}
	key := m.ID + "/" + strconv.FormatInt(m.Epoch, 10)
	admitted, retried := s.agentLogs.admit(key, b.Seq, len(b.Lines), time.Now())
	if !retried {
		for _, line := range b.Lines[:admitted] {
			// Info, not the worker's level: the API's WARN/ERROR alarms count the API's own health.
			s.log.Info("worker agent log", "allocation_id", m.ID, "epoch", m.Epoch, "seq", b.Seq,
				"worker_time", line.At, "worker_level", line.Level, "worker_msg", line.Msg, "worker_attrs", line.Attrs)
		}
		if lost := b.Dropped + len(b.Lines) - admitted; lost > 0 {
			s.log.Info("worker agent log lines dropped", "allocation_id", m.ID, "epoch", m.Epoch, "seq", b.Seq, "dropped", lost)
		}
	}
	return d.PutAgentLog(ctx, m, b)
}

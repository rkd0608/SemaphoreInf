package appdir

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/diagnostics"
)

// The worker agent's own WARN and ERROR lines leave the machine on its authenticated agent
// link (docs/operations/failure-lookup.md). The API writes each line to its own log for
// operators; the customer sees only the level and the fixed message, as platform lines of the
// allocation's app, never the attributes.

const (
	// MaxAgentLogLines bounds one batch; the agent sends at most one batch every few seconds.
	MaxAgentLogLines = 64
	// MaxAgentLogMsgBytes and MaxAgentLogAttrsBytes cut one line's message and attributes.
	MaxAgentLogMsgBytes   = 256
	MaxAgentLogAttrsBytes = 2 << 10
	// agentLogBytesPerMinute caps what one allocation stores per minute for its customer.
	agentLogBytesPerMinute = 64 << 10
	agentLogIncarnation    = "platform:agent:"
)

// AgentLogLine is one WARN or ERROR line of the agent's own log. Attrs is the line's
// attributes as a JSON object, for operators only.
type AgentLogLine struct {
	At    time.Time       `json:"t"`
	Level string          `json:"level"`
	Msg   string          `json:"msg"`
	Attrs json.RawMessage `json:"attrs,omitempty"`
}

// AgentLogBatch is numbered by the sending agent process and retried with the same number.
// Dropped counts lines the agent could not keep or send.
type AgentLogBatch struct {
	Seq     int64          `json:"seq"`
	Lines   []AgentLogLine `json:"lines"`
	Dropped int            `json:"dropped,omitempty"`
}

// AgentLogDirectory stores the customer-safe part of an agent's log.
type AgentLogDirectory interface {
	PutAgentLog(ctx context.Context, m Member, b AgentLogBatch) error
}

// CleanAgentLogBatch validates a batch and returns a copy with every line bounded and redacted.
func CleanAgentLogBatch(b AgentLogBatch) (AgentLogBatch, error) {
	switch {
	case b.Seq <= 0:
		return AgentLogBatch{}, fmt.Errorf("%w: seq must be positive", ErrInvalid)
	case len(b.Lines) > MaxAgentLogLines:
		return AgentLogBatch{}, fmt.Errorf("%w: at most %d agent log lines", ErrInvalid, MaxAgentLogLines)
	case b.Dropped < 0 || b.Dropped > 1<<30:
		return AgentLogBatch{}, fmt.Errorf("%w: dropped", ErrInvalid)
	case len(b.Lines) == 0 && b.Dropped == 0:
		return AgentLogBatch{}, fmt.Errorf("%w: empty batch", ErrInvalid)
	}
	out := AgentLogBatch{Seq: b.Seq, Dropped: b.Dropped, Lines: make([]AgentLogLine, 0, len(b.Lines))}
	for _, l := range b.Lines {
		if l.Level != "WARN" && l.Level != "ERROR" {
			return AgentLogBatch{}, fmt.Errorf("%w: agent log level must be WARN or ERROR", ErrInvalid)
		}
		out.Lines = append(out.Lines, AgentLogLine{
			At: l.At.UTC(), Level: l.Level, Msg: boundText(diagnostics.Redact(l.Msg), MaxAgentLogMsgBytes),
			Attrs: cleanAgentLogAttrs(l.Attrs),
		})
	}
	return out, nil
}

// cleanAgentLogAttrs keeps a redacted JSON object of bounded size, or a JSON string of its cut text.
func cleanAgentLogAttrs(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	text := diagnostics.Redact(string(raw))
	if len(text) <= MaxAgentLogAttrsBytes && json.Valid([]byte(text)) && strings.HasPrefix(strings.TrimSpace(text), "{") {
		return json.RawMessage(text)
	}
	quoted, _ := json.Marshal(boundText(text, MaxAgentLogAttrsBytes))
	return quoted
}

func boundText(text string, limit int) string {
	text = strings.ReplaceAll(strings.ToValidUTF8(text, "?"), "\x00", "?")
	if len(text) <= limit {
		return text
	}
	n := limit
	for n > 0 && !utf8.RuneStart(text[n]) {
		n--
	}
	return text[:n] + logCutMarker
}

// AgentLogText is the customer's line for an agent log line: level and message only.
func AgentLogText(l AgentLogLine) string {
	return "agent " + strings.ToLower(l.Level) + ": " + l.Msg
}

// PutAgentLog stores the customer-safe part of a batch as platform lines of the allocation's
// organization app, for the member's live epoch. Workers of no organization app store
// nothing. Past the per-minute cap only the loss count is kept. A repeated seq is ignored.
func (d PreparedWorkerDirectory) PutAgentLog(ctx context.Context, m Member, b AgentLogBatch) error {
	b, err := CleanAgentLogBatch(b)
	if err != nil {
		return err
	}
	lines := make([]LogLine, len(b.Lines))
	size := 0
	for i, l := range b.Lines {
		lines[i] = LogLine{At: l.At, Stream: "platform", Text: AgentLogText(l)}
		size += len(lines[i].Text)
	}
	incarnation := agentLogIncarnation + strconv.FormatInt(m.Epoch, 10)
	return d.inTx(ctx, m, func(tx pgx.Tx) error {
		var org, app, revision string
		err := tx.QueryRow(ctx, `
SELECT v.org_id, v.app, v.revision_id FROM app_allocations a
JOIN app_org_revisions v ON v.revision_id = a.org_revision_id
WHERE a.allocation_id=$1`, m.ID).Scan(&org, &app, &revision)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var recent int64
		if err := tx.QueryRow(ctx, `
SELECT COALESCE(sum(bytes), 0) FROM app_log_batches
WHERE replica_id=$1 AND incarnation=$2 AND created_at > clock_timestamp() - interval '1 minute'`,
			m.ID, incarnation).Scan(&recent); err != nil {
			return err
		}
		dropped := b.Dropped
		if recent+int64(size) > agentLogBytesPerMinute {
			dropped += len(lines)
			lines, size = []LogLine{}, 0
		}
		raw, err := json.Marshal(lines)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
INSERT INTO app_log_batches (org_id, app, revision, replica_id, incarnation, seq, lines, line_count, bytes, dropped)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
ON CONFLICT (replica_id, incarnation, seq) DO NOTHING`,
			org, app, revision, m.ID, incarnation, b.Seq, raw, len(lines), size, dropped)
		return err
	})
}

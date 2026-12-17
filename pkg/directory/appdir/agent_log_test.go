package appdir

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestCleanAgentLogBatchBoundsAndRedacts(t *testing.T) {
	long := strings.Repeat("é", MaxAgentLogMsgBytes)
	b, err := CleanAgentLogBatch(AgentLogBatch{Seq: 1, Lines: []AgentLogLine{
		{Level: "ERROR", Msg: long, Attrs: json.RawMessage(`{"error":"Authorization: Bearer sk-live-abcdefghijklmnop"}`)},
		{Level: "WARN", Msg: "x", Attrs: json.RawMessage(`{"blob":"` + strings.Repeat("a", MaxAgentLogAttrsBytes) + `"}`)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if got := b.Lines[0].Msg; len(got) > MaxAgentLogMsgBytes+len(logCutMarker) || !strings.HasSuffix(got, logCutMarker) || !json.Valid([]byte(`"`+got+`"`)) {
		t.Fatalf("message not cut on a rune: %d bytes", len(got))
	}
	if strings.Contains(string(b.Lines[0].Attrs), "sk-live-abcdefghijklmnop") || !json.Valid(b.Lines[0].Attrs) {
		t.Fatalf("attributes not redacted: %s", b.Lines[0].Attrs)
	}
	var cut string
	if err := json.Unmarshal(b.Lines[1].Attrs, &cut); err != nil || len(cut) > MaxAgentLogAttrsBytes+len(logCutMarker) {
		t.Fatalf("oversized attributes are not a cut string: %v %d", err, len(cut))
	}
	for _, bad := range []AgentLogBatch{
		{Seq: 0, Lines: []AgentLogLine{{Level: "WARN"}}},
		{Seq: 1},
		{Seq: 1, Lines: []AgentLogLine{{Level: "INFO", Msg: "chatty"}}},
		{Seq: 1, Lines: make([]AgentLogLine, MaxAgentLogLines+1)},
		{Seq: 1, Dropped: -1, Lines: []AgentLogLine{{Level: "WARN"}}},
	} {
		if _, err := CleanAgentLogBatch(bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("accepted %+v: %v", bad, err)
		}
	}
}

// The customer sees the agent's level and message as platform lines of its own app, never the
// attributes; a repeated batch is stored once; past the cap only the loss count is kept.
func TestPgAgentLogReachesTheAppAsPlatformLines(t *testing.T) {
	f := newPreparedFleet(t)
	spec := f.spec
	spec.Name, spec.Artifacts = "agentlog", nil
	view, err := f.s.DeployOrgAppWithImageProof(f.ctx, f.key, f.org, spec.Name, f.specJSON(spec), f.digest(spec), nil, f.proof)
	if err != nil {
		t.Fatal(err)
	}
	allocation, err := f.alloc.AllocatePreparedRevision(f.ctx, f.org, spec.Name, view.ActiveRevision, 1)
	if err != nil {
		t.Fatal(err)
	}
	q, err := f.s.NewWorkerChallenge(f.ctx, allocation.ID, "fixture-public-key")
	if err != nil {
		t.Fatal(err)
	}
	credential, err := f.s.RedeemWorkerChallenge(f.ctx, q, WorkerRoute{Host: "10.0.0.9", IngressPort: 18443})
	if err != nil {
		t.Fatal(err)
	}
	dir := PreparedWorkerDirectory{Store: f.s, WorkerToken: credential.Token}
	member, err := dir.Join(f.ctx, KindAgent, allocation.ID, "10.0.0.9", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	start, err := f.s.StreamLogs(f.ctx, f.org, spec.Name, StreamCursor{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	batch := AgentLogBatch{Seq: 1, Lines: []AgentLogLine{{
		At: time.Now(), Level: "ERROR", Msg: "artifact verification failed",
		Attrs: json.RawMessage(`{"error":"s3://internal-bucket/key mismatch","replica_id":"r1"}`),
	}}}
	for range 2 {
		if err := dir.PutAgentLog(f.ctx, member, batch); err != nil {
			t.Fatal(err)
		}
	}
	page, err := f.s.StreamLogs(f.ctx, f.org, spec.Name, start.Cursor, 0)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, row := range page.Rows {
		if strings.HasPrefix(row.Row.Incarnation, "platform:agent:") {
			if row.Row.Replica != allocation.ID {
				t.Fatalf("agent line filed under %q", row.Row.Replica)
			}
			for _, line := range row.Row.Lines {
				got = append(got, line.Stream+" "+line.Text)
			}
		}
	}
	if len(got) != 1 || got[0] != "platform agent error: artifact verification failed" {
		t.Fatalf("customer lines %q", got)
	}
	// Past the per-minute cap the lines are counted, not stored.
	big := AgentLogBatch{Seq: 2}
	for range MaxAgentLogLines {
		big.Lines = append(big.Lines, AgentLogLine{At: time.Now(), Level: "WARN", Msg: strings.Repeat("w", MaxAgentLogMsgBytes)})
	}
	for seq := int64(2); seq < 8; seq++ {
		big.Seq = seq
		if err := dir.PutAgentLog(f.ctx, member, big); err != nil {
			t.Fatal(err)
		}
	}
	var stored, dropped int64
	if err := f.s.pool.QueryRow(f.ctx, `SELECT COALESCE(sum(bytes),0), COALESCE(sum(dropped),0) FROM app_log_batches
		WHERE replica_id=$1 AND incarnation LIKE 'platform:agent:%'`, allocation.ID).Scan(&stored, &dropped); err != nil {
		t.Fatal(err)
	}
	if stored > agentLogBytesPerMinute || dropped == 0 {
		t.Fatalf("stored %d bytes, dropped %d", stored, dropped)
	}
	// A stale epoch is fenced.
	stale := member
	stale.Epoch--
	if err := dir.PutAgentLog(f.ctx, stale, AgentLogBatch{Seq: 9, Dropped: 1}); !errors.Is(err, ErrFenced) {
		t.Fatalf("stale epoch: %v", err)
	}
}

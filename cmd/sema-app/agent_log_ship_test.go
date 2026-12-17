package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

func TestAgentLogTeeKeepsWarningsWithTheirAttributes(t *testing.T) {
	var out bytes.Buffer
	ship := newAgentLogShipper()
	log := slog.New(newAgentLogTee(slog.NewJSONHandler(&out, nil), ship)).With("allocation_id", "alloc-1")
	log.Info("worker boot stage", "stage", "enroll")
	log.WithGroup("artifact").Warn("weights check slow", "file", "model.safetensors")
	log.Error("container start failed", "replica_id", "rep-1", "error", errors.New("exit status 125"))
	if got := strings.Count(out.String(), "\n"); got != 3 {
		t.Fatalf("the worker's own log lost lines: %d", got)
	}
	b := ship.take()
	if b == nil || b.Seq != 1 || len(b.Lines) != 2 {
		t.Fatalf("kept %+v", b)
	}
	warn, failed := b.Lines[0], b.Lines[1]
	if warn.Level != "WARN" || warn.Msg != "weights check slow" || failed.Level != "ERROR" || failed.At.IsZero() {
		t.Fatalf("lines %+v", b.Lines)
	}
	var attrs map[string]any
	if err := json.Unmarshal(failed.Attrs, &attrs); err != nil || attrs["replica_id"] != "rep-1" ||
		attrs["allocation_id"] != "alloc-1" || attrs["error"] != "exit status 125" || attrs["msg"] != nil || attrs["level"] != nil {
		t.Fatalf("error attributes %s %v", failed.Attrs, err)
	}
	if err := json.Unmarshal(warn.Attrs, &attrs); err != nil || attrs["artifact"].(map[string]any)["file"] != "model.safetensors" {
		t.Fatalf("grouped attributes %s %v", warn.Attrs, err)
	}
}

func TestAgentLogShipperIsBoundedAndRetries(t *testing.T) {
	now := time.Now()
	ship := newAgentLogShipper()
	ship.now = func() time.Time { return now }
	for i := range agentLogKeepPerMinute + 5 {
		ship.keep(appdir.AgentLogLine{Level: "WARN", Msg: "line " + string(rune('a'+i%26))})
	}
	var sent []appdir.AgentLogBatch
	send := func(_ context.Context, b appdir.AgentLogBatch) error {
		sent = append(sent, b)
		return nil
	}
	ship.flush(t.Context(), send)
	if len(sent) != 1 || len(sent[0].Lines) != agentLogKeepPerMinute || sent[0].Dropped != 5 {
		t.Fatalf("first minute: %d batches", len(sent))
	}

	// Before the worker joins (and between epochs) a batch waits, keeping its number.
	now = now.Add(time.Minute)
	ship.keep(appdir.AgentLogLine{Level: "ERROR", Msg: "enroll failed"})
	fenced := func(context.Context, appdir.AgentLogBatch) error { return appdir.ErrFenced }
	for range 10 {
		ship.flush(t.Context(), fenced)
	}
	sent = nil
	ship.flush(t.Context(), send)
	if len(sent) != 1 || sent[0].Seq != 2 || sent[0].Lines[0].Msg != "enroll failed" {
		t.Fatalf("after join: %+v", sent)
	}

	// An API that refuses the operation (an older release) costs a few tries, then the loss is counted.
	ship.keep(appdir.AgentLogLine{Level: "WARN", Msg: "lost"})
	refused := func(context.Context, appdir.AgentLogBatch) error { return errors.New("agent api agent_log: 404") }
	for range agentLogAttempts {
		ship.flush(t.Context(), refused)
	}
	sent = nil
	ship.flush(t.Context(), send)
	if len(sent) != 1 || sent[0].Seq != 4 || sent[0].Dropped != 1 || len(sent[0].Lines) != 0 {
		t.Fatalf("given-up batch not reported as lost: %+v", sent)
	}
}

func TestAgentLogShipperSendsWhatIsLeftOnStop(t *testing.T) {
	ship := newAgentLogShipper()
	got := make(chan appdir.AgentLogBatch, 4)
	stop := shipAgentLog(ship, func(_ context.Context, b appdir.AgentLogBatch) error {
		got <- b
		return nil
	})
	ship.keep(appdir.AgentLogLine{Level: "ERROR", Msg: "prepared worker stopped"})
	stop()
	select {
	case b := <-got:
		if b.Lines[0].Msg != "prepared worker stopped" {
			t.Fatalf("sent %+v", b)
		}
	default:
		t.Fatal("the final line stayed on the machine")
	}
}

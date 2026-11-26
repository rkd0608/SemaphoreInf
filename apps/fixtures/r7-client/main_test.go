package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestProbeReportPreservesPartialOutput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "partial.json")
	out := result{SessionID: "session", Text: "partial", Chunks: 1, ChunkAtMS: []float64{10}}
	if err := writeProbeResult(path, out); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var parsed result
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed.Complete || parsed.SessionID != out.SessionID || parsed.Text != out.Text || parsed.Chunks != 1 || len(parsed.ChunkAtMS) != 1 {
		t.Fatalf("partial samples were lost: %+v", parsed)
	}
}

func TestTranscriptionRequiresCompletedNonemptyText(t *testing.T) {
	for _, raw := range []string{`{"type":"session.created"}`, `{"type":"conversation.item.input_audio_transcription.delta","delta":"hello"}`} {
		if text, err := transcriptEvent([]byte(raw)); err != nil || text != "" {
			t.Fatal(text, err)
		}
	}
	for _, raw := range []string{`{"type":"error"}`, `{"type":"conversation.item.input_audio_transcription.completed","transcript":" "}`, `invalid`} {
		if _, err := transcriptEvent([]byte(raw)); err == nil {
			t.Fatal("accepted unsuccessful transcription", raw)
		}
	}
	if text, err := transcriptEvent([]byte(`{"type":"conversation.item.input_audio_transcription.completed","transcript":"Hello there."}`)); err != nil || text != "Hello there." {
		t.Fatal(text, err)
	}
}

func TestCompletionExtractsModelTextAndRejectsErrors(t *testing.T) {
	if text, err := completionEvent([]byte(`{"choices":[{"text":"Blue"}]}`)); err != nil || text != "Blue" {
		t.Fatal(text, err)
	}
	if _, err := completionEvent([]byte(`{"error":{"message":"failed"}}`)); err == nil {
		t.Fatal("error accepted as output")
	}
}

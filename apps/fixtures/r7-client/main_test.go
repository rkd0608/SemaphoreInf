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

// Speaches 0.8.1 rejects turn_detection=null (PartialSession allows TurnDetection | NotGiven),
// so the setup must send a complete TurnDetection with create_response disabled.
func TestSessionUpdateSendsValidTurnDetectionWithoutResponses(t *testing.T) {
	var update struct {
		Type    string `json:"type"`
		Session struct {
			TurnDetection *struct {
				Type              string   `json:"type"`
				CreateResponse    *bool    `json:"create_response"`
				PrefixPaddingMS   *int     `json:"prefix_padding_ms"`
				SilenceDurationMS *int     `json:"silence_duration_ms"`
				Threshold         *float64 `json:"threshold"`
			} `json:"turn_detection"`
			Transcription struct {
				Model    string `json:"model"`
				Language string `json:"language"`
			} `json:"input_audio_transcription"`
		} `json:"session"`
	}
	if err := json.Unmarshal(sessionUpdate("whisper"), &update); err != nil {
		t.Fatal(err)
	}
	td := update.Session.TurnDetection
	if update.Type != "session.update" || td == nil || td.Type != "server_vad" {
		t.Fatalf("turn_detection must be a server_vad object: %+v", update)
	}
	if td.CreateResponse == nil || *td.CreateResponse || td.PrefixPaddingMS == nil || td.SilenceDurationMS == nil || td.Threshold == nil {
		t.Fatalf("turn_detection must be complete with create_response=false: %+v", td)
	}
	if *td.Threshold < 0 || *td.Threshold > 1 {
		t.Fatalf("threshold out of range: %v", *td.Threshold)
	}
	if update.Session.Transcription.Model != "whisper" || update.Session.Transcription.Language != "en" {
		t.Fatalf("transcription model not carried: %+v", update.Session.Transcription)
	}
}

func TestSetupEventToleratesOnlyThePinnedPaddingNotice(t *testing.T) {
	padding := `{"type":"error","error":{"type":"invalid_request_error","message":"Specifying ` + "`session.turn_detection.prefix_padding_ms`" + ` is not supported. The server either does not support this field or it is not configurable."}}`
	cases := []struct {
		raw     string
		updated bool
		fails   bool
	}{
		{`{"type":"session.created"}`, false, false},
		{padding, false, false},
		{`{"type":"session.updated"}`, true, false},
		{`{"type":"error","error":{"type":"invalid_request_error","message":"Specifying ` + "`session.input_audio_format`" + ` is not supported."}}`, false, true},
		{`{"type":"error","error":{"type":"server_error","message":"boom"}}`, false, true},
		{`{"type":"error"}`, false, true},
		{`invalid`, false, true},
	}
	for _, c := range cases {
		updated, err := setupEvent([]byte(c.raw))
		if updated != c.updated || (err != nil) != c.fails {
			t.Fatalf("%s: updated=%v err=%v", c.raw, updated, err)
		}
	}
}

// The pinned server order (session_event_router.py): the padding notice, then session.updated.
func TestSetupSequenceFromThePinnedServerCompletes(t *testing.T) {
	sequence := []string{
		`{"type":"session.created"}`,
		`{"type":"error","error":{"type":"invalid_request_error","message":"` + paddingNotice + ` The server either does not support this field or it is not configurable."}}`,
		`{"type":"session.updated"}`,
	}
	for i, raw := range sequence {
		updated, err := setupEvent([]byte(raw))
		if err != nil || updated != (i == len(sequence)-1) {
			t.Fatalf("step %d: updated=%v err=%v", i, updated, err)
		}
	}
}

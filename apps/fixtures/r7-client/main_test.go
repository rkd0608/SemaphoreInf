package main

import "testing"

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

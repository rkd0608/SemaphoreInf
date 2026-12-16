package modelapi

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSpeechRejectsEmptyNonAudioAndMalformedSuccess(t *testing.T) {
	for _, tc := range []struct {
		name, contentType string
		body              []byte
	}{
		{"empty", "audio/wav", nil},
		{"json", "application/json", []byte(`{"error":"private engine detail"}`)},
		{"fake WAV", "audio/wav", make([]byte, 48)},
		{"header only", "audio/wav", testSpeechWAVHeader(0)},
		{"truncated data", "audio/wav", append(testSpeechWAVHeader(10), 0, 0)},
		{"odd PCM", "audio/wav", append(testSpeechWAVHeader(0), 0, 0, 0)},
		{"wrong rate", "audio/wav", func() []byte { h := append(testSpeechWAVHeader(4), 0, 0, 0, 0); h[24] = 0; return h }()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				_, _ = w.Write(tc.body)
			}))
			defer engine.Close()
			model, _ := testCatalog(t, engine.URL).Model("qwen3-tts")
			rec := httptest.NewRecorder()
			result, err := (Proxy{}).Speech(t.Context(), rec, model, SpeechRequest{Input: "hello"})
			if err == nil || result.Delivered {
				t.Fatalf("invalid 200 response became billable: %+v %v", result, err)
			}
			if strings.Contains(rec.Body.String(), "private engine detail") {
				t.Fatal("upstream error leaked as audio")
			}
		})
	}
}

func TestSpeechWAVPrefixIsBoundedAndSupportsMetadata(t *testing.T) {
	h := testSpeechWAVHeader(4)
	withJunk := append([]byte{}, h[:36]...)
	withJunk = append(withJunk, []byte{'J', 'U', 'N', 'K', 2, 0, 0, 0, 0, 0}...)
	withJunk = append(withJunk, h[36:]...)
	// Include the metadata in the RIFF length.
	withJunk[4] = byte(4 + 36 + 10)
	parsed, err := readSpeechWAV(bytes.NewReader(withJunk), 24000)
	if err != nil || len(parsed.prefix) != 54 {
		t.Fatalf("bounded metadata: %+v %v", parsed, err)
	}
	hostile := append([]byte{}, h[:12]...)
	hostile = append(hostile, []byte{'J', 'U', 'N', 'K', 0xff, 0xff, 0xff, 0x7f}...)
	if _, err := readSpeechWAV(bytes.NewReader(hostile), 24000); err == nil {
		t.Fatal("unbounded metadata accepted")
	}
}

package diagnostics

import (
	"strings"
	"testing"
)

func TestRedactRemovesKnownCredentials(t *testing.T) {
	hex64 := strings.Repeat("ab", 32)
	for _, tc := range []struct{ name, in, leaked string }{
		{"session grant", "dial with sg_" + hex64 + " now", "sg_" + hex64},
		{"resume grant", "reattach with rs_" + hex64 + " now", "rs_" + hex64},
		{"attach ticket", "ticket=wa_" + hex64, hex64},
		{"agent token", "SEMA_AGENT_TOKEN=at_" + hex64, hex64},
		{"tenant key", "key sk_" + hex64 + ".", hex64},
		{"service key", "svc_" + hex64, hex64},
		{"cli token", "cli_" + hex64, hex64},
		{"bearer", "Authorization: Bearer eyJhbGciOi.payload-part.signature-part", "payload-part"},
		{"bearer opaque", "authorization: bearer abcdef0123456789xyz", "abcdef0123456789xyz"},
		{"jwt", "token eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.SflKxwRJSMeKKF2QT4fwpMeJf36", "SflKxwRJSMeKKF2QT4fwpMeJf36"},
		{"aws key id", "using AKIAIOSFODNN7EXAMPLE for s3", "AKIAIOSFODNN7EXAMPLE"},
		{"aws secret", "aws_secret_access_key = wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", "wJalrXUtnFEMI"},
		{"url credentials", "connect postgres://admin:hunter2@db.internal:5432/app", "hunter2"},
		{"password pair", `password="correct horse battery"`, "correct horse"},
		{"secret yaml", "client_secret: s3cr3t-value-123", "s3cr3t-value-123"},
		{"api key", "API_KEY=abc123def456", "abc123def456"},
		{"pem", "-----BEGIN RSA PRIVATE KEY-----\nMIIEpAIBAAKCAQEA\n-----END RSA PRIVATE KEY-----", "MIIEpAIBAAKCAQEA"},
	} {
		got := Redact(tc.in)
		if strings.Contains(got, tc.leaked) {
			t.Fatalf("%s: %q still contains %q", tc.name, got, tc.leaked)
		}
		if !strings.Contains(got, Redacted) {
			t.Fatalf("%s: %q has no redaction marker", tc.name, got)
		}
	}
}

func TestRedactKeepsOrdinaryOutput(t *testing.T) {
	for _, line := range []string{
		"server listening on 0.0.0.0:8080",
		"loaded 7 layers in 1.2 s; token count 4096",
		"org_" + strings.Repeat("ab", 32) + " request req_123", // identifiers, not credentials
		"GET /health 200",
		"",
	} {
		if got := Redact(line); got != line {
			t.Fatalf("ordinary output changed: %q -> %q", line, got)
		}
	}
}

func TestPlainTextEscapesControlSequences(t *testing.T) {
	in := "ok\tline\n\x1b[2J\x1b]0;evil title\x07wipe\rcarriage\x00nul\u202erev"
	got := PlainText(in)
	for _, bad := range []string{"\x1b", "\x07", "\r", "\x00", "\u202e"} {
		if strings.Contains(got, bad) {
			t.Fatalf("control character %q survived: %q", bad, got)
		}
	}
	if !strings.Contains(got, "ok\tline\n") || !strings.Contains(got, "wipe") {
		t.Fatalf("readable text lost: %q", got)
	}
}

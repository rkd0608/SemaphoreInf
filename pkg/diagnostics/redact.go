// Package diagnostics scrubs untrusted app output before it is stored or shown (OPS-03,
// ADR-067). Redaction is pattern-based: it reduces accidental credential leaks; it does not
// make app output safe to trust.
package diagnostics

import (
	"fmt"
	"regexp"
	"strings"
)

// Redacted replaces every removed credential.
const Redacted = "[REDACTED]"

type rule struct {
	pattern     *regexp.Regexp
	replacement string
}

// rules run in order: whole blocks first, then tokens, then key/value pairs.
var rules = []rule{
	// PEM private key blocks, including one cut off by the tail bound.
	{regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?(?:-----END [A-Z0-9 ]*PRIVATE KEY-----|$)`), Redacted},
	// Credentials in URLs: scheme://user:password@host.
	{regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)[^/\s:@]+:[^/\s@]+@`), "${1}" + Redacted + "@"},
	// Bearer tokens.
	{regexp.MustCompile(`(?i)(\bbearer\s+)[A-Za-z0-9._~+/=-]{8,}`), "${1}" + Redacted},
	// JSON Web Tokens.
	{regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]{5,}`), Redacted},
	// The platform's own credentials: session and resume grants, attach tickets, agent tokens, tenant
	// keys, service keys and CLI tokens.
	{regexp.MustCompile(`\b(sg|rs|wa|at|sk|svc|cli)_[A-Za-z0-9]{16,}`), "${1}_" + Redacted},
	// AWS access key IDs.
	{regexp.MustCompile(`\b(?:AKIA|ASIA)[A-Z0-9]{16}\b`), Redacted},
	// key=value and key: value pairs whose key names a credential.
	{regexp.MustCompile(`(?i)\b([A-Za-z0-9_.-]*(?:password|passwd|pwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|credential)[A-Za-z0-9_.-]*)(\s*[:=]\s*)("[^"\n]*"|'[^'\n]*'|[^\s,;&]+)`), "${1}${2}" + Redacted},
}

// Redact removes known credential forms from s.
func Redact(s string) string {
	for _, r := range rules {
		s = r.pattern.ReplaceAllString(s, r.replacement)
	}
	return s
}

// PlainText escapes control characters, terminal escape sequences and bidirectional overrides,
// keeping newlines and tabs, so stored output cannot rewrite the reader's terminal.
func PlainText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\n' || r == '\t':
			b.WriteRune(r)
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f):
			fmt.Fprintf(&b, `\x%02x`, r)
		case (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) || r == 0x200e || r == 0x200f:
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

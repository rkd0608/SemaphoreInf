package main

import (
	"hash/fnv"
	"strings"

	"github.com/semaphoreinf/platform/cmd/sema-app/term"
)

// workerTones give each worker one colour for the whole stream, so interleaved lines from
// several workers stay readable. Red and amber are left for errors and sessions.
var workerTones = []term.Tone{term.ToneBlue, term.ToneOrange, term.ToneGreen, term.ToneMuted}

func workerTone(replica string) term.Tone {
	h := fnv.New32a()
	_, _ = h.Write([]byte(replica))
	return workerTones[h.Sum32()%uint32(len(workerTones))]
}

// styledLogLine is one followed line at a terminal: local time, the worker in its colour,
// the session the line was written in (when the platform knows it), then the text. stderr
// is red; the platform's own events are dim rules. No level is ever inferred from the text.
func styledLogLine(m term.Mode, replica string, l followLine) string {
	stamp := m.Paint(term.ToneDim, l.At.Local().Format("15:04:05"))
	worker := m.Paint(workerTone(replica), m.Fit(short(replica, 10), 10)) + strings.Repeat(" ", 10-min(len([]rune(short(replica, 10))), 10))
	if l.Stream == "platform" {
		return stamp + "  " + m.Paint(term.ToneDim, m.Text("── "+short(replica, 10)+" "+inert(m, strings.TrimSpace(l.Text))+" ──"))
	}
	session := strings.Repeat(" ", 9)
	if l.SessionID != "" {
		session = m.Paint(term.ToneAmber, short(l.SessionID, 8)) + " "
	}
	text := inert(m, strings.TrimRight(l.Text, "\r\n"))
	if l.Stream == "stderr" {
		text = m.Paint(term.ToneError, text)
	}
	return stamp + "  " + worker + " " + session + text
}

// inert shows control characters in app output as visible marks, so a line cannot move the
// cursor, recolour the screen or rewrite the terminal's title. Tabs are kept.
func inert(m term.Mode, s string) string {
	mark := "?"
	if m.Unicode {
		mark = "�"
	}
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\t':
			return r
		case r < 0x20, r == 0x7f, r >= 0x80 && r <= 0x9f:
			return []rune(mark)[0]
		}
		return r
	}, s)
}

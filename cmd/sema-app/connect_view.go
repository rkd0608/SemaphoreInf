package main

import (
	"fmt"
	"io"
	"os"

	"github.com/semaphoreinf/platform/cmd/sema-app/term"
)

func writerMode(w io.Writer) term.Mode {
	if m, ok := w.(modeWriter); ok {
		return m.termMode()
	}
	if f, ok := w.(*os.File); ok {
		return term.Detect(f, os.Getenv)
	}
	return term.Plain
}

// printConnectSummary reports what connect measured. Plain streams keep the one-line
// summary; a terminal gets one step per boundary, each with its measured time.
func printConnectSummary(diag io.Writer, result connectResult) {
	mode := writerMode(diag)
	if mode == term.Plain {
		say(diag, "session %s · grant %s · first output %s · total %s · %d bytes in %d chunks",
			result.SessionID, ms(result.Grant), ms(result.FirstOutput), ms(result.Total), result.Bytes, result.Chunks)
		return
	}
	session := "session " + result.SessionID
	if result.Attempts > 1 {
		session += fmt.Sprintf(" · %d attempts", result.Attempts)
	}
	chunks := "chunks"
	if result.Chunks == 1 {
		chunks = "chunk"
	}
	for _, line := range []string{
		"",
		mode.Render(term.Step{Glyph: term.GlyphDone, Label: "Session granted", Detail: session, Elapsed: result.Grant}),
		mode.Render(term.Step{Glyph: term.GlyphDone, Label: "First output", Detail: result.Transport, Elapsed: result.FirstOutput}),
		mode.Render(term.Step{Glyph: term.GlyphDone, Label: "Complete", Detail: fmt.Sprintf("%s in %d %s", byteSize(result.Bytes), result.Chunks, chunks), Elapsed: result.Total}),
		mode.Next(fmt.Sprintf("%-26s", "sema-app app logs --follow"), "see what the app did"),
	} {
		_ = term.Println(diag, line)
	}
}

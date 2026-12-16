package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/semaphoreinf/platform/cmd/sema-app/term"
)

// deletePrompt is where app delete asks for confirmation.
type deletePrompt struct {
	in          io.Reader
	out         io.Writer
	interactive bool // a person is at a terminal on both the input and the prompt
	mode        term.Mode
}

func terminalDeletePrompt() deletePrompt {
	interactive := term.IsTerminal(os.Stdin) && term.IsTerminal(os.Stderr)
	return deletePrompt{in: os.Stdin, out: os.Stderr, interactive: interactive, mode: term.Detect(os.Stderr, os.Getenv)}
}

// confirmAppDelete lets a delete go ahead with --yes, or after the person types the app's
// name at a terminal. Anywhere else it refuses, so a script never deletes by accident.
func confirmAppDelete(app string, yes bool, p deletePrompt) error {
	if yes {
		return nil
	}
	if !p.interactive {
		return usageError(fmt.Sprintf("app delete needs --yes when it is not run in a terminal; %s was not deleted", app))
	}
	m := p.mode
	fmt.Fprintln(p.out, m.Glyph(term.GlyphWarn)+" "+m.Bold("This deletes "+app)+m.Paint(term.ToneMuted, ": it drains open sessions, stops every worker and removes its images."))
	fmt.Fprint(p.out, "  Type "+m.Paint(term.ToneAmber, app)+" to delete it: ")
	line, err := bufio.NewReader(io.LimitReader(p.in, 256)).ReadString('\n')
	if err != nil && line == "" {
		return usageError(app + " was not deleted")
	}
	if strings.TrimSpace(line) != app {
		return usageError(fmt.Sprintf("the name did not match; %s was not deleted", app))
	}
	return nil
}

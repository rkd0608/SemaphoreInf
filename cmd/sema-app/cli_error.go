package main

import (
	"fmt"
	"io"
	"strings"

	"github.com/semaphoreinf/platform/cmd/sema-app/term"
)

// printCLIError writes a failed command's error. Plain streams keep the historical
// "sema-app: <error>" line that scripts match on. A terminal gets the error as a failure
// marker and its first line, with any further lines (the reason and fix) beneath it.
func printCLIError(out io.Writer, mode term.Mode, err error) {
	if mode == term.Plain {
		fmt.Fprintln(out, "sema-app:", err)
		return
	}
	lines := strings.Split(strings.TrimRight(err.Error(), "\n"), "\n")
	failure := term.Failure{What: lines[0]}
	if len(lines) > 1 {
		failure.Why = strings.Join(dedent(lines[1:]), "\n  ")
	}
	fmt.Fprintln(out, mode.RenderFailure(failure))
}

// dedent removes the indent the lines share, keeping their indent relative to each other.
func dedent(lines []string) []string {
	common := -1
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " "))
		if common < 0 || indent < common {
			common = indent
		}
	}
	out := make([]string, len(lines))
	for i, line := range lines {
		if len(line) >= common && common > 0 {
			line = line[common:]
		}
		out[i] = line
	}
	return out
}

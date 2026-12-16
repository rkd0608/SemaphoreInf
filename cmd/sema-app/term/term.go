// Package term renders sema-app's terminal output: colour, glyphs, step lines and the
// spinner. It decides once per stream what that stream can show. A pipe, a file, CI,
// TERM=dumb or NO_COLOR get plain ASCII text with no escape codes and no animation.
package term

import (
	"os"
	"strings"
)

// Mode is what one output stream can show. The zero value is plain text.
type Mode struct {
	// Interactive streams are terminals a person is watching: they may animate.
	Interactive bool
	// Color allows ANSI colour; TrueColor allows 24-bit colour instead of the 256-colour set.
	Color     bool
	TrueColor bool
	// Unicode allows the glyphs ✓ ● ✗ › and the ▰▱ spinner; otherwise + * x > and -\|/.
	Unicode bool
}

// Plain is the mode for pipes, files and machine readers.
var Plain = Mode{}

// Detect returns the mode for f under the given environment lookup (os.Getenv in
// production). It never reads the environment itself, so tests stay hermetic.
func Detect(f *os.File, getenv func(string) string) Mode {
	if f == nil || !isTerminal(f.Fd()) {
		return Plain
	}
	return ForTerminal(getenv)
}

// IsTerminal reports whether f is a terminal, for input as well as output.
func IsTerminal(f *os.File) bool { return f != nil && isTerminal(f.Fd()) }

// ForTerminal is the mode of a terminal stream under the given environment.
func ForTerminal(getenv func(string) string) Mode {
	if getenv("TERM") == "dumb" {
		return Plain
	}
	mode := Mode{Interactive: getenv("CI") == "", Unicode: utf8Locale(getenv)}
	if _, set := lookup(getenv, "NO_COLOR"); !set {
		mode.Color = true
		colorterm := strings.ToLower(getenv("COLORTERM"))
		mode.TrueColor = colorterm == "truecolor" || colorterm == "24bit"
	}
	return mode
}

// NO_COLOR applies when set to any non-empty value (no-color.org).
func lookup(getenv func(string) string, name string) (string, bool) {
	value := getenv(name)
	return value, value != ""
}

// utf8Locale follows POSIX precedence: LC_ALL, then LC_CTYPE, then LANG. An unset locale
// on a terminal is treated as UTF-8, which every supported terminal speaks; C and POSIX
// are not.
func utf8Locale(getenv func(string) string) bool {
	for _, name := range []string{"LC_ALL", "LC_CTYPE", "LANG"} {
		value := getenv(name)
		if value == "" {
			continue
		}
		lower := strings.ToLower(value)
		return strings.Contains(lower, "utf-8") || strings.Contains(lower, "utf8")
	}
	return true
}

package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/semaphoreinf/platform/cmd/sema-app/term"
)

func TestPrintCLIError(t *testing.T) {
	err := errors.New("echo is already deployed\n  Stage the change:\n    sema-app deployment stage")
	var plain strings.Builder
	printCLIError(&plain, term.Plain, err)
	if plain.String() != "sema-app: "+err.Error()+"\n" {
		t.Fatalf("plain = %q", plain.String())
	}
	var tty strings.Builder
	printCLIError(&tty, term.Mode{Interactive: true, Unicode: true}, err)
	want := "✗ echo is already deployed\n  Stage the change:\n    sema-app deployment stage\n"
	if tty.String() != want {
		t.Fatalf("terminal = %q\nwant %q", tty.String(), want)
	}
}

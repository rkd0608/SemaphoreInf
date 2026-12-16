package main

import (
	"errors"
	"fmt"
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

func TestAPIErrorDetail(t *testing.T) {
	for body, want := range map[string][2]string{
		`{"ok":false,"error":"stage replacements","code":"stage_required","docs":"errors#stage_required"}`: {"stage replacements", "stage_required"},
		`{"ok":false,"error":"old server"}`:                    {"old server", ""},
		`{"ok":false,"error":"x","code":"Bad Code\u001b[31m"}`: {"x", ""},
		`not json`: {"", ""},
	} {
		reason, code := apiErrorDetail(strings.NewReader(body))
		if reason != want[0] || code != want[1] {
			t.Errorf("%s: %q %q, want %q", body, reason, code, want)
		}
	}
}

func TestPrintCLIErrorShowsCode(t *testing.T) {
	err := fmt.Errorf("deploy: %w", cliHTTPError{api: "organization API", status: 409, reason: "stage replacements", code: "stage_required"})
	var tty strings.Builder
	printCLIError(&tty, term.Mode{Interactive: true, Unicode: true}, err)
	if !strings.HasSuffix(tty.String(), "\n  code stage_required\n  docs https://docs.semafore.app/errors#stage_required\n") {
		t.Fatalf("terminal = %q", tty.String())
	}
	var plain strings.Builder
	printCLIError(&plain, term.Plain, err)
	if plain.String() != "sema-app: deploy: organization API returned HTTP 409: stage replacements\n" {
		t.Fatalf("plain = %q", plain.String())
	}
}

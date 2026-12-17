package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/semaphoreinf/platform/cmd/sema-app/term"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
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

// A customer can paste the line naming the request; operators search logs by it.
func TestPrintCLIErrorShowsRequestID(t *testing.T) {
	err := fmt.Errorf("list: %w", cliHTTPError{api: "organization API", status: 503, reason: "service temporarily unavailable", code: "unavailable", requestID: "req_ABCDEFGHIJKLMNOPQRSTUVWXYZ"})
	var tty strings.Builder
	printCLIError(&tty, term.Mode{Interactive: true, Unicode: true}, err)
	if !strings.Contains(tty.String(), "\n  request req_ABCDEFGHIJKLMNOPQRSTUVWXYZ\n") {
		t.Fatalf("terminal = %q", tty.String())
	}
	var plain strings.Builder
	printCLIError(&plain, term.Plain, err)
	want := "sema-app: list: organization API returned HTTP 503: service temporarily unavailable\nsema-app: request req_ABCDEFGHIJKLMNOPQRSTUVWXYZ\n"
	if plain.String() != want {
		t.Fatalf("plain = %q\nwant %q", plain.String(), want)
	}
}

// A failed import names its job, the specific failure and where it is documented.
func TestPrintCLIErrorExplainsImportFailure(t *testing.T) {
	job := appdir.ArtifactImport{ID: "imp_" + strings.Repeat("a", 64), State: "failed", FailureCode: "storage_quota_exceeded",
		FailureMessage: "Your organization's artifact storage quota is full."}
	err := importJobError{job: job}
	for _, part := range []string{job.ID, "failed", job.FailureMessage, "import-status --job " + job.ID} {
		if !strings.Contains(err.Error(), part) {
			t.Fatalf("%q lacks %q", err.Error(), part)
		}
	}
	var tty strings.Builder
	printCLIError(&tty, term.Mode{Interactive: true, Unicode: true}, err)
	if !strings.HasSuffix(tty.String(), "  code storage_quota_exceeded\n  docs https://docs.semafore.app/errors#storage_quota_exceeded\n") {
		t.Fatalf("terminal = %q", tty.String())
	}
	var plain strings.Builder
	printCLIError(&plain, term.Plain, err)
	if !strings.HasPrefix(plain.String(), "sema-app: artifact import "+job.ID+" failed (storage_quota_exceeded): ") || strings.Count(plain.String(), job.ID) != 2 {
		t.Fatalf("plain = %q", plain.String())
	}
	cancelled := importJobError{job: appdir.ArtifactImport{ID: job.ID, State: "cancelled"}}
	if strings.Contains(cancelled.Error(), "code") || !strings.Contains(cancelled.Error(), "cancelled") {
		t.Fatalf("cancelled = %q", cancelled.Error())
	}
}

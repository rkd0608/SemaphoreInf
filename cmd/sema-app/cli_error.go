package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/semaphoreinf/platform/cmd/sema-app/term"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// codedError is a failure with a documented machine code (an API error or a job failure).
type codedError interface {
	error
	failureCode() string
}

// referencedError names the ID an operator searches platform logs by: a request or job ID.
type referencedError interface {
	error
	failureReference() (kind, id string)
}

// printCLIError writes a failed command's error. Plain streams keep the historical
// "sema-app: <error>" line that scripts match on. A terminal gets the error as a failure
// marker and its first line, with any further lines (the reason and fix) beneath it.
// Either way the request or job ID follows when the message does not already show it.
func printCLIError(out io.Writer, mode term.Mode, err error) {
	var ref referencedError
	kind, id := "", ""
	if errors.As(err, &ref) {
		if kind, id = ref.failureReference(); strings.Contains(err.Error(), id) {
			id = ""
		}
	}
	if mode == term.Plain {
		fmt.Fprintln(out, "sema-app:", err)
		if id != "" {
			fmt.Fprintln(out, "sema-app:", kind, id)
		}
		return
	}
	lines := strings.Split(strings.TrimRight(err.Error(), "\n"), "\n")
	failure := term.Failure{What: lines[0]}
	if len(lines) > 1 {
		failure.Why = strings.Join(dedent(lines[1:]), "\n  ")
	}
	fmt.Fprintln(out, mode.RenderFailure(failure))
	var coded codedError
	if errors.As(err, &coded) && coded.failureCode() != "" {
		// The code is what scripts and the error reference use; the message may change.
		fmt.Fprintln(out, "  "+mode.Paint(term.ToneDim, "code "+coded.failureCode()))
		fmt.Fprintln(out, "  "+mode.Paint(term.ToneDim, "docs "+errorDocsURL(coded.failureCode())))
	}
	if id != "" {
		fmt.Fprintln(out, "  "+mode.Paint(term.ToneDim, kind+" "+id))
	}
}

// shownError is a failure a screen has already explained; main exits with its code
// without printing it again.
type shownError struct{ error }

func (e shownError) Unwrap() error { return e.error }

// importJobError is an import job that ended without a bundle. Its message is the API's
// catalog text for the failure code, never the server's underlying error.
type importJobError struct{ job appdir.ArtifactImport }

func (e importJobError) Error() string {
	id := e.job.ID
	if e.failureCode() == "" {
		return fmt.Sprintf("artifact import %s %s; inspect it with artifact import-status --job %s", id, e.job.State, id)
	}
	message := oneLine(e.job.FailureMessage)
	if message == "" {
		message = "no reason was given"
	}
	return fmt.Sprintf("artifact import %s %s (%s): %s\n  Inspect it with sema-app artifact import-status --job %s", id, e.job.State, e.failureCode(), message, id)
}

func (e importJobError) failureCode() string {
	if apiErrorCode.MatchString(e.job.FailureCode) {
		return e.job.FailureCode
	}
	return ""
}

func (e importJobError) failureReference() (string, string) { return "job", e.job.ID }

func (e cliHTTPError) failureCode() string { return e.code }

func (e cliHTTPError) failureReference() (string, string) { return "request", e.requestID }

// responseRequestID is the organization API's X-Request-ID, when it has the server's shape.
func responseRequestID(resp *http.Response) string {
	if id := resp.Header.Get("X-Request-ID"); orgAPIRequestID.MatchString(id) {
		return id
	}
	return ""
}

// oneLine bounds server text for a terminal: control characters become spaces.
func oneLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	if len(s) > maxAPIErrorReason {
		s = s[:maxAPIErrorReason]
	}
	return strings.TrimSpace(s)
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

// docsOrigin is the docs site; every API error code has an entry on its error reference.
const docsOrigin = "https://docs.semafore.app"

// errorDocsURL is the error reference entry for an API error or import failure code
// (appapi.ErrorCode.Docs, appartifact.ImportFailure.Docs).
func errorDocsURL(code string) string { return docsOrigin + "/errors#" + code }

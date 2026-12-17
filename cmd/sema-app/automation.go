package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"unicode"
)

var (
	errCLIUsage                 = errors.New("invalid command usage")
	errNoOrganizationCredential = errors.New("valid organization credential required")
)

func usageError(message string) error { return fmt.Errorf("%w: %s", errCLIUsage, message) }

// errInterrupted ends a command the person stopped with Ctrl-C after it already said what
// keeps running. It exits 130 and prints nothing more.
var errInterrupted error = interruptedError{}

type interruptedError struct{}

func (interruptedError) Error() string        { return "interrupted" }
func (interruptedError) Is(target error) bool { return target == context.Canceled }

// timeoutError is a wait that ran out; it exits 5 like other timeouts, with its own message.
type timeoutError struct{ message string }

func (e timeoutError) Error() string      { return e.message }
func (timeoutError) Is(target error) bool { return target == context.DeadlineExceeded }

func parseAutomationFlags(flags *flag.FlagSet, args []string) error {
	err := flags.Parse(args)
	if err == nil || errors.Is(err, flag.ErrHelp) {
		return err
	}
	return usageError(err.Error())
}

func jsonOutputFlag(flags *flag.FlagSet) *bool {
	var explicit bool
	flags.Func("output", "machine-readable result format (json)", func(value string) error {
		if value != "json" {
			return errors.New("--output must be json")
		}
		explicit = true
		return nil
	})
	return &explicit
}

type cliHTTPError struct {
	api       string
	status    int
	retryable bool
	// reason is the API's own fixed error message, bounded and without control characters.
	reason string
	// code is the API's machine error code (for example stage_required), when it sent one.
	code string
	// requestID is the API's X-Request-ID; operators find the request's log lines by it.
	requestID string
}

func (e cliHTTPError) Error() string {
	if e.reason != "" {
		return fmt.Sprintf("%s returned HTTP %d: %s", e.api, e.status, e.reason)
	}
	return fmt.Sprintf("%s returned HTTP %d", e.api, e.status)
}

const maxAPIErrorReason = 300

// apiErrorReason reads the error field of an API error envelope for display. Control
// characters become spaces so a response cannot rewrite the terminal.
func apiErrorReason(body io.Reader) string {
	reason, _ := apiErrorDetail(body)
	return reason
}

// apiErrorCode accepts only the code shape the API defines, so a response cannot inject text.
var apiErrorCode = regexp.MustCompile(`^[a-z][a-z_]{0,62}[a-z]$`)

// apiErrorDetail reads an API error envelope's message and machine code.
func apiErrorDetail(body io.Reader) (reason, code string) {
	var envelope struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	if json.NewDecoder(io.LimitReader(body, 16<<10)).Decode(&envelope) != nil {
		return "", ""
	}
	if apiErrorCode.MatchString(envelope.Code) {
		code = envelope.Code
	}
	reason = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, envelope.Error)
	reason = strings.Join(strings.Fields(reason), " ")
	if runes := []rune(reason); len(runes) > maxAPIErrorReason {
		reason = string(runes[:maxAPIErrorReason]) + "…"
	}
	return reason, code
}

func cliExitCode(err error) int {
	var api cliHTTPError
	switch {
	case err == nil:
		return 0
	case errors.Is(err, context.Canceled):
		return 130
	case errors.Is(err, errCLIUsage):
		return 2
	case errors.Is(err, errNoCLICredential), errors.Is(err, errNoOrganizationCredential):
		return 3
	case errors.Is(err, context.DeadlineExceeded):
		return 5
	case errors.As(err, &api):
		switch api.status {
		case http.StatusUnauthorized, http.StatusForbidden:
			return 3
		case http.StatusTooManyRequests:
			return 4
		}
		if api.retryable {
			return 4
		}
	}
	return 1
}

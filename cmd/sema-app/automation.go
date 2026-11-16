package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
)

var (
	errCLIUsage                 = errors.New("invalid command usage")
	errNoOrganizationCredential = errors.New("valid organization credential required")
)

func usageError(message string) error { return fmt.Errorf("%w: %s", errCLIUsage, message) }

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
}

func (e cliHTTPError) Error() string {
	return fmt.Sprintf("%s returned HTTP %d", e.api, e.status)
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

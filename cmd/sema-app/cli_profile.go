package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"regexp"
)

// cliProfileName is the form of SEMA_CLI_PROFILE: one short lower-case name.
var cliProfileName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// validCLIProfile accepts an empty profile (the default) or a short lower-case name.
func validCLIProfile(profile string) error {
	if profile == "" || cliProfileName.MatchString(profile) {
		return nil
	}
	return errors.New("SEMA_CLI_PROFILE must be 1-32 lower-case letters, digits or hyphens")
}

// credentialAccount names one stored session: the origin, plus the profile when one is set.
// The default profile keeps the entry earlier versions wrote.
func credentialAccount(origin, profile string) string {
	if profile == "" {
		return fmt.Sprintf("%x", sha256.Sum256([]byte(origin)))
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(origin+"\x00profile\x00"+profile)))
}

func cliProfile() string { return os.Getenv("SEMA_CLI_PROFILE") }

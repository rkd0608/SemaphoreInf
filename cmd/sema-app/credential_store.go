package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/semaphoreinf/platform/pkg/appauth"
)

const cliKeychainService = "com.semaphoreinf.cli"

type osCLICredentials struct{}

// keychainAccount names the stored session for origin under the current SEMA_CLI_PROFILE.
func keychainAccount(origin string) string {
	return credentialAccount(origin, cliProfile())
}

// Login and logout both read and modify one OS entry. Serialize those commands per origin.
// The lock file holds no credential and remains in place to keep one lock inode.
func lockCLIAuth(origin string) (*os.File, error) {
	root, err := os.UserCacheDir()
	if err != nil {
		return nil, errors.New("could not locate the CLI authentication lock directory")
	}
	dir := filepath.Join(root, "semaphoreinf", "auth")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create CLI authentication lock directory: %w", err)
	}
	lock, err := os.OpenFile(filepath.Join(dir, keychainAccount(origin)+".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open CLI authentication lock: %w", err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = lock.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errors.New("another authentication command is running for this origin")
		}
		return nil, fmt.Errorf("lock CLI authentication: %w", err)
	}
	return lock, nil
}

func (osCLICredentials) load(ctx context.Context, origin string) (string, error) {
	account := keychainAccount(origin)
	var output []byte
	var err error
	switch runtime.GOOS {
	case "darwin":
		output, err = credentialCommand(ctx, "", "/usr/bin/security", "find-generic-password", "-s", cliKeychainService, "-a", account, "-w")
	case "linux":
		output, err = credentialCommand(ctx, "", "secret-tool", "lookup", "service", cliKeychainService, "account", account)
	default:
		return "", errors.New("OS credential storage is supported on macOS and Linux")
	}
	if err != nil {
		return "", err
	}
	token := strings.TrimSpace(string(output))
	if !appauth.ValidCLIToken(token) {
		return "", errors.New("the OS credential store returned an invalid SemaphoreInf session")
	}
	return token, nil
}

func (store osCLICredentials) save(ctx context.Context, origin, token string) error {
	if !appauth.ValidCLIToken(token) {
		return errors.New("invalid SemaphoreInf session for the OS credential store")
	}
	account := keychainAccount(origin)
	var err error
	switch runtime.GOOS {
	case "darwin":
		// The command is read from stdin. All interpolated values have fixed shell-safe alphabets.
		command := "add-generic-password -U -s " + cliKeychainService + " -a " + account + " -w " + token + "\n"
		_, err = credentialCommand(ctx, command, "/usr/bin/security", "-i")
	case "linux":
		_, err = credentialCommand(ctx, token, "secret-tool", "store", "--label=SemaphoreInf CLI", "service", cliKeychainService, "account", account)
	default:
		return errors.New("OS credential storage is supported on macOS and Linux")
	}
	if err != nil {
		return err
	}
	// macOS interactive security can exit successfully after an individual command fails.
	if saved, err := store.load(ctx, origin); err != nil || saved != token {
		return errors.New("could not confirm the session was saved in the OS credential store")
	}
	return nil
}

func (osCLICredentials) remove(ctx context.Context, origin string) error {
	account := keychainAccount(origin)
	var err error
	switch runtime.GOOS {
	case "darwin":
		_, err = credentialCommand(ctx, "", "/usr/bin/security", "delete-generic-password", "-s", cliKeychainService, "-a", account)
	case "linux":
		_, err = credentialCommand(ctx, "", "secret-tool", "clear", "service", cliKeychainService, "account", account)
	default:
		return errors.New("OS credential storage is supported on macOS and Linux")
	}
	if errors.Is(err, errNoCLICredential) {
		return nil
	}
	return err
}

func credentialCommand(ctx context.Context, input, program string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Stdin = strings.NewReader(input)
	output, err := cmd.Output()
	if err == nil {
		return output, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if (program == "/usr/bin/security" && exit.ExitCode() == 44) ||
			(program == "secret-tool" && (args[0] == "lookup" || args[0] == "clear") && exit.ExitCode() == 1 && len(exit.Stderr) == 0) {
			return nil, errNoCLICredential
		}
	}
	if program == "secret-tool" {
		return nil, errors.New("linux credential storage requires secret-tool and an unlocked Secret Service keyring")
	}
	return nil, errors.New("could not access the macOS Keychain")
}

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
)

func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	fn()
	os.Stderr = old
	_ = w.Close()
	out, _ := io.ReadAll(r)
	return string(out)
}

var helpFlagLine = regexp.MustCompile(`(?m)^  -([a-z0-9-]+)`)

func listedFlags(help string) []string {
	var names []string
	for _, m := range helpFlagLine.FindAllStringSubmatch(help, -1) {
		names = append(names, m[1])
	}
	sort.Strings(names)
	return names
}

func sorted(names []string) []string {
	out := slices.Clone(names)
	sort.Strings(out)
	return out
}

// Each action's --help lists exactly the flags that action reads, not the whole shared set.
func TestActionHelpListsOnlyItsFlags(t *testing.T) {
	t.Setenv("SEMA_API_URL", "http://127.0.0.1:1")
	t.Setenv("HOME", t.TempDir())
	check := func(t *testing.T, want []string, call func()) {
		t.Helper()
		got := listedFlags(captureStderr(t, call))
		if !slices.Equal(got, sorted(want)) {
			t.Fatalf("help flags = %v, want %v", got, sorted(want))
		}
	}
	for verb, want := range appActionFlags {
		t.Run("app "+verb, func(t *testing.T) {
			check(t, want, func() { _ = runClient("app", []string{verb, "--help"}) })
		})
	}
	for action, want := range orgActionFlags {
		t.Run(action, func(t *testing.T) {
			parts := regexp.MustCompile(` `).Split(action, 2)
			check(t, want, func() { _ = runOrganizationClient(parts[0], []string{parts[1], "--help"}) })
		})
	}
	for action, want := range authActionFlags {
		t.Run("auth "+action, func(t *testing.T) {
			args := []string{"auth", action, "--help"}
			if action == "whoami" {
				args = []string{"whoami", "--help"}
			}
			check(t, want, func() { _ = run(args) })
		})
	}
	t.Run("validate", func(t *testing.T) {
		check(t, []string{"spec", "output"}, func() { _ = run([]string{"validate", "--help"}) })
	})
}

// app output was removed on purpose (TestOrganizationAppOutputSettingRemoved); help must not offer it.
func TestAppHelpDoesNotOfferOutput(t *testing.T) {
	if slices.Contains(regexp.MustCompile(`\s+`).Split(lookupCLICommand("app").actions, -1), "output") {
		t.Fatal("app actions still list output")
	}
}

// Top-level help and completion show customer commands; help --all adds the operator ones.
func TestHelpHidesOperatorCommands(t *testing.T) {
	var short, all strings.Builder
	if err := printCLIHelp(&short); err != nil {
		t.Fatal(err)
	}
	if err := printCLIHelpAll(&all, true); err != nil {
		t.Fatal(err)
	}
	for _, shell := range []string{"bash", "zsh", "fish"} {
		var script strings.Builder
		if err := writeCLICompletion(&script, shell); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"controller", "migrate", "durable-gateway"} {
			if strings.Contains(script.String(), name) {
				t.Fatalf("%s completion offers operator command %s", shell, name)
			}
		}
		if !strings.Contains(script.String(), "deploy") {
			t.Fatalf("%s completion lost deploy", shell)
		}
	}
	for _, command := range cliCommands {
		line := "  " + command.name + " "
		if command.operator == strings.Contains(short.String(), line) {
			t.Fatalf("help shows %s = %v, operator = %v", command.name, strings.Contains(short.String(), line), command.operator)
		}
		if !strings.Contains(all.String(), line) {
			t.Fatalf("help --all omits %s", command.name)
		}
	}
	if !strings.Contains(short.String(), "sema-app help --all") {
		t.Fatal("help does not say how to see operator commands")
	}
}

// Exit codes: a wait that ran out is 5; a Ctrl-C that already said what keeps running is 130.
func TestExitCodesForTimeoutAndInterrupt(t *testing.T) {
	if got := cliExitCode(timeoutError{"still running"}); got != 5 {
		t.Fatalf("timeout exit = %d, want 5", got)
	}
	if got := cliExitCode(errInterrupted); got != 130 {
		t.Fatalf("interrupt exit = %d, want 130", got)
	}
	if got := cliExitCode(fmt.Errorf("deploy: %w", errInterrupted)); got != 130 {
		t.Fatalf("wrapped interrupt exit = %d, want 130", got)
	}
}

func TestVersionJSON(t *testing.T) {
	var out strings.Builder
	if err := printCLIVersion([]string{"--output", "json"}, &out); err != nil {
		t.Fatal(err)
	}
	var got map[string]string
	if err := json.Unmarshal([]byte(out.String()), &got); err != nil || got["version"] != cliVersion || got["platform"] != cliPlatform() {
		t.Fatalf("version json = %q (%v)", out.String(), err)
	}
	if err := printCLIVersion([]string{"--bogus"}, &out); cliExitCode(err) != 2 {
		t.Fatalf("bad flag exit = %d", cliExitCode(err))
	}
}

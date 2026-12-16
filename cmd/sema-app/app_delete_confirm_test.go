package main

import (
	"strings"
	"testing"

	"github.com/semaphoreinf/platform/cmd/sema-app/term"
)

func TestConfirmAppDelete(t *testing.T) {
	for _, tc := range []struct {
		name        string
		yes         bool
		interactive bool
		typed       string
		ok          bool
	}{
		{"--yes skips the prompt", true, false, "", true},
		{"piped without --yes refuses", false, false, "my-app\n", false},
		{"typed name deletes", false, true, "my-app\n", true},
		{"surrounding spaces are fine", false, true, "  my-app  \n", true},
		{"wrong name refuses", false, true, "my-ap\n", false},
		{"empty input refuses", false, true, "", false},
		{"no newline still matches", false, true, "my-app", true},
	} {
		var out strings.Builder
		err := confirmAppDelete("my-app", tc.yes, deletePrompt{in: strings.NewReader(tc.typed), out: &out, interactive: tc.interactive, mode: term.Plain})
		if (err == nil) != tc.ok {
			t.Errorf("%s: err = %v", tc.name, err)
		}
		if err != nil && (cliExitCode(err) != 2 || !strings.Contains(err.Error(), "not deleted")) {
			t.Errorf("%s: refusal %v (exit %d)", tc.name, err, cliExitCode(err))
		}
		if tc.interactive && !tc.yes && !strings.Contains(out.String(), "Type my-app to delete it") {
			t.Errorf("%s: prompt %q", tc.name, out.String())
		}
	}
}

// Under go test stdin is not a terminal, so app delete without --yes refuses before any
// request is made.
func TestAppDeleteWithoutYesRefusesWhenPiped(t *testing.T) {
	t.Setenv("SEMA_API_URL", "http://127.0.0.1:1")
	t.Setenv("HOME", t.TempDir())
	err := runClient("app", []string{"delete", "--name", "my-app", "--org", "org_fixture"})
	if cliExitCode(err) != 2 || !strings.Contains(err.Error(), "needs --yes") {
		t.Fatalf("err = %v", err)
	}
}

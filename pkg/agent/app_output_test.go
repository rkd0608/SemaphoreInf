package agent

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appsecret"
)

func TestFollowOutputReadsBothStreamsWithTimestampsAndSince(t *testing.T) {
	dir := t.TempDir()
	docker, record := dir+"/docker", dir+"/args"
	long := strings.Repeat("y", maxFollowLine+500)
	script := `#!/bin/sh
printf '%s\n' "$@" > ` + record + `
echo '2026-11-19T05:00:00.000000001Z hello'
echo '2026-11-19T05:00:00.000000003Z err line' >&2
echo '2026-11-19T05:00:00.000000002Z ` + long + `'
printf 'no timestamp\r\n'
`
	if err := os.WriteFile(docker, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	r := &AppReplica{opts: AppReplicaOptions{Docker: docker}, container: "c0ffee"}
	since := time.Date(2026, 11, 19, 4, 59, 0, 5, time.UTC)
	var got []OutputLine
	var incs []string
	if err := r.FollowOutput(t.Context(), since, func(inc string, l OutputLine) {
		incs = append(incs, inc)
		got = append(got, l)
	}); err != nil {
		t.Fatal(err)
	}
	args, _ := os.ReadFile(record)
	if strings.Join(strings.Fields(string(args)), " ") != "logs --follow --timestamps --since 2026-11-19T04:59:00.000000005Z c0ffee" {
		t.Fatalf("args %q", args)
	}
	byText := map[string]OutputLine{}
	for i, l := range got {
		if incs[i] != "c0ffee" {
			t.Fatalf("incarnation %q", incs[i])
		}
		byText[l.Text[:min(len(l.Text), 12)]] = l
	}
	if len(got) != 4 {
		t.Fatalf("lines %d: %+v", len(got), got)
	}
	if l := byText["hello"]; l.Stream != "stdout" || l.At.Nanosecond() != 1 {
		t.Fatalf("hello %+v", l)
	}
	if l := byText["err line"]; l.Stream != "stderr" {
		t.Fatalf("stderr %+v", l)
	}
	if l := byText["yyyyyyyyyyyy"]; len(l.Text) != maxFollowLine-len("2026-11-19T05:00:00.000000002Z ") {
		t.Fatalf("long line kept %d bytes", len(l.Text))
	}
	if l := byText["no timestamp"]; l.Text != "no timestamp" || l.At.IsZero() {
		t.Fatalf("plain line %+v", l)
	}
}

func TestFollowOutputRefusesSecretBearingAndMissingContainers(t *testing.T) {
	emit := func(string, OutputLine) { t.Fatal("emitted") }
	if err := (&AppReplica{}).FollowOutput(t.Context(), time.Time{}, emit); err == nil {
		t.Fatal("followed without a container")
	}
	secret := &AppReplica{container: "c", opts: AppReplicaOptions{LoadSecrets: func(context.Context) ([]appsecret.RuntimeSecret, error) { return nil, nil }}}
	if err := secret.FollowOutput(t.Context(), time.Time{}, emit); err == nil || !strings.Contains(err.Error(), "secret-bearing") {
		t.Fatalf("followed a secret-bearing container: %v", err)
	}
}

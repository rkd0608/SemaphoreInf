package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

func scriptedDeletion(phases ...string) (func(context.Context, bool) (appdir.OrgAppDeletion, error), *[]bool) {
	var calls []bool
	return func(_ context.Context, first bool) (appdir.OrgAppDeletion, error) {
		calls = append(calls, first)
		i := min(len(calls)-1, len(phases)-1)
		return appdir.OrgAppDeletion{App: "my-app", Phase: phases[i], OpenSessions: 1, UnreleasedReplicas: 1}, nil
	}, &calls
}

func TestOrgAppDeleteWaitsThroughPhases(t *testing.T) {
	read, calls := scriptedDeletion("draining", "draining", "cleanup_pending", "deleted")
	var out bytes.Buffer
	if err := waitForOrgAppDelete(context.Background(), read, time.Second, time.Millisecond, false, &out); err != nil {
		t.Fatal(err)
	}
	if !(*calls)[0] || (*calls)[1] {
		t.Fatalf("calls = %v, want one DELETE then reads", *calls)
	}
	text := out.String()
	for _, want := range []string{"no new sessions", "stopping 1 worker", "Deleted my-app"} {
		if !strings.Contains(text, want) {
			t.Errorf("output lacks %q:\n%s", want, text)
		}
	}
	if strings.Count(text, "no new sessions") != 1 {
		t.Errorf("a repeated phase was printed twice:\n%s", text)
	}
}

func TestOrgAppDeleteNoWaitAndTimeout(t *testing.T) {
	read, calls := scriptedDeletion("draining")
	var out bytes.Buffer
	if err := waitForOrgAppDelete(context.Background(), read, 0, time.Millisecond, false, &out); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 || !strings.Contains(out.String(), "continues") {
		t.Fatalf("--wait 0: calls %v output %q", *calls, out.String())
	}
	read, _ = scriptedDeletion("draining")
	err := waitForOrgAppDelete(context.Background(), read, 10*time.Millisecond, time.Millisecond, false, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "continues") || !strings.Contains(err.Error(), "draining") {
		t.Fatalf("timeout err = %v", err)
	}
}

func TestOrgAppDeleteReportsARefusal(t *testing.T) {
	read := func(context.Context, bool) (appdir.OrgAppDeletion, error) {
		return appdir.OrgAppDeletion{}, errors.New("organization action not permitted")
	}
	if err := waitForOrgAppDelete(context.Background(), read, time.Second, time.Millisecond, false, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "not permitted") {
		t.Fatalf("err = %v", err)
	}
}

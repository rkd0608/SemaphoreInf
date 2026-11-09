package execprov

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// script writes a fake provider program whose behaviour per op comes from MODE files.
func script(t *testing.T, body string) []string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "provider.sh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nop=$1\nreq=$(cat)\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
	return []string{path}
}

func TestCreateOutcomesFollowTheProtocol(t *testing.T) {
	ctx := context.Background()
	req := appdir.CreateRequest{AllocationID: "c-1", Cluster: "c", AgentToken: "at_secret"}
	cases := map[string]struct {
		body       string
		ref, ep    string
		notCreated bool
		ambiguous  bool
	}{
		"success with tunnel endpoint": {body: `echo '{"ok":true,"ref":"sb-1","endpoint":"https://t.example"}'`, ref: "sb-1", ep: "https://t.example"},
		"definite failure":             {body: `echo '{"ok":false,"not_created":true,"error":"quota"}'`, notCreated: true},
		"crash is ambiguous":           {body: `echo boom >&2; exit 3`, ambiguous: true},
		"failure without not_created":  {body: `echo '{"ok":false,"error":"timeout"}'`, ambiguous: true},
	}
	for name, tc := range cases {
		p, _ := New(script(t, tc.body))
		got, err := p.Create(ctx, req)
		switch {
		case tc.ref != "":
			if err != nil || got.Ref != tc.ref || got.Endpoint != tc.ep {
				t.Fatalf("%s: %+v %v", name, got, err)
			}
		case tc.notCreated:
			if !errors.Is(err, appdir.ErrNotCreated) {
				t.Fatalf("%s: want ErrNotCreated, got %v", name, err)
			}
		case tc.ambiguous:
			if err == nil || errors.Is(err, appdir.ErrNotCreated) {
				t.Fatalf("%s: want an ambiguous error, got %v", name, err)
			}
		}
	}
}

func TestTokenTravelsOnStdinOnly(t *testing.T) {
	dir := t.TempDir()
	argv, env, stdin := filepath.Join(dir, "argv"), filepath.Join(dir, "env"), filepath.Join(dir, "stdin")
	p, _ := New(script(t, `echo "$@" > `+argv+`; env > `+env+`; echo "$req" > `+stdin+`; echo '{"ok":true,"ref":"sb-1"}'`))
	if _, err := p.Create(context.Background(), appdir.CreateRequest{AllocationID: "c-1", AgentToken: "at_secret_token"}); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{argv, env} {
		data, _ := os.ReadFile(f)
		if strings.Contains(string(data), "at_secret_token") {
			t.Fatalf("token leaked into %s", filepath.Base(f))
		}
	}
	if data, _ := os.ReadFile(stdin); !strings.Contains(string(data), "at_secret_token") {
		t.Fatal("token not delivered on stdin")
	}
}

func TestListAndTerminate(t *testing.T) {
	ctx := context.Background()
	p, _ := New(script(t, `case $op in
list) echo '{"ok":true,"resources":[{"allocation_id":"c-1","ref":"sb-1","running":true},{"allocation_id":"c-2","ref":"sb-2","running":false}]}';;
terminate) echo '{"ok":true}';;
esac`))
	res, err := p.List(ctx, "c")
	if err != nil || len(res) != 2 || res[0].AllocationID != "c-1" || !res[0].Running || res[1].Running {
		t.Fatalf("list %+v %v", res, err)
	}
	if err := p.Terminate(ctx, "sb-1"); err != nil {
		t.Fatal(err)
	}
	bad, _ := New(script(t, `echo '{"ok":false,"error":"api down"}'`))
	if _, err := bad.List(ctx, "c"); err == nil {
		t.Fatal("failed list reported success")
	}
	if err := bad.Terminate(ctx, "sb-1"); err == nil {
		t.Fatal("failed terminate reported success")
	}
}

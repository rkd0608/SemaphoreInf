package runnerlink

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory"
	"github.com/semaphoreinf/platform/pkg/protocol/sessionpb"
)

func python(t *testing.T) string {
	t.Helper()
	p := os.Getenv("SEMA_TEST_PYTHON")
	if p == "" {
		t.Skip("SEMA_TEST_PYTHON required")
	}
	return p
}

func realMesh(t *testing.T) *ProcessMesh {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(), "PYTHONPATH="+root+"/protocol/python:"+root+"/adapters/src:"+root+"/runner/src")
	m, err := NewProcessMesh(context.Background(), python(t), []string{"-m", "semaphore_runner.testing", "--fake", "--session", "s", "--runner", "r", "--profile", root + "/adapters/profiles/fake_duplex.yaml", "--snapshots", t.TempDir()}, env)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	return m
}

func liveLease() directory.Epoch {
	return directory.Epoch{SessionID: "s", OwnerRunner: "r", Epoch: 1, ExpiresAt: time.Now().Add(10 * time.Second)}
}

func TestPythonReadyIdentityAndStreaming(t *testing.T) {
	ctx := context.Background()
	m := realMesh(t)
	e := liveLease()
	wrong := e
	wrong.OwnerRunner = "foreign"
	if err := m.ConfirmLease(ctx, wrong); err == nil {
		t.Fatal("foreign owner acknowledged ready")
	}
	if err := m.ConfirmLease(ctx, e); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"input_audio_buffer.append", "input_audio_buffer.commit"} {
		if err := m.Send(ctx, &sessionpb.Envelope{SessionId: "s", LeaseEpoch: 1, Kind: kind, PayloadJson: []byte(`{"audio":"AA=="}`)}); err != nil {
			t.Fatal(err)
		}
	}
	read, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	found := false
	for !found {
		frame, err := m.Next(read)
		if err != nil {
			t.Fatal(err)
		}
		found = frame.Kind == "response.output_audio.delta"
	}
	if err := m.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	// A parent cannot refresh the same process with a backwards ownership epoch.
	newer := e
	newer.Epoch = 2
	if err := m.ConfirmLease(ctx, newer); err != nil {
		t.Fatal(err)
	}
	if err := m.ConfirmLease(ctx, e); err == nil {
		t.Fatal("backwards epoch accepted")
	}
	expired := e
	expired.ExpiresAt = time.Now().Add(-time.Second)
	if err := m.ConfirmLease(ctx, expired); err == nil {
		t.Fatal("expired lease")
	}
	excessive := e
	excessive.Epoch = 3
	excessive.ExpiresAt = time.Now().Add(time.Hour)
	if err := m.ConfirmLease(ctx, excessive); err == nil {
		t.Fatal("unbounded lease accepted")
	}
}

func TestRunnerStartsUnarmedAndFencesAtExpiry(t *testing.T) {
	m := realMesh(t)
	if err := m.Tick(context.Background()); err == nil {
		t.Fatal("unarmed runner emitted usage")
	}
	armed := realMesh(t)
	if err := armed.ConfirmLease(context.Background(), liveLease()); err != nil {
		t.Fatal(err)
	}
	e := liveLease()
	e.ExpiresAt = time.Now().Add(50 * time.Millisecond)
	if err := armed.ConfirmLease(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Until(e.ExpiresAt) + 10*time.Millisecond)
	if err := armed.Tick(context.Background()); err == nil {
		t.Fatal("expired child emitted usage")
	}
	if err := armed.ConfirmLease(context.Background(), liveLease()); err == nil {
		t.Fatal("fenced child silently revived")
	}
}

func TestProcessFailuresAndBounds(t *testing.T) {
	ctx := context.Background()
	if _, err := NewProcessMesh(ctx, "/missing/program", nil, nil); err == nil {
		t.Fatal("missing binary started")
	}
	for _, tc := range []struct{ name, script string }{
		{"bad_json", "import sys;sys.stdin.readline();print('not-json',flush=True)"},
		{"wrong_identity", "import sys,json;sys.stdin.readline();print(json.dumps({'ready':True,'session_id':'wrong','runner_id':'r','epoch':1}),flush=True)"},
		{"bad_base64", "import sys,json;sys.stdin.readline();print(json.dumps({'frames':['@@']}),flush=True)"},
		{"bad_proto", "import sys,json;sys.stdin.readline();print(json.dumps({'frames':['/w==']}),flush=True)"},
		{"saturation", "import sys,json;sys.stdin.readline();print(json.dumps({'frames':['']*257}),flush=True)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, err := NewProcessMesh(ctx, python(t), []string{"-c", tc.script}, os.Environ())
			if err != nil {
				t.Fatal(err)
			}
			defer m.Close()
			if err = m.ConfirmLease(ctx, liveLease()); err == nil {
				t.Fatal("malformed child response accepted")
			}
		})
	}
	m, err := NewProcessMesh(ctx, python(t), []string{"-c", "import sys,time;sys.stdin.readline();time.sleep(30)"}, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	deadline, cancel := context.WithTimeout(ctx, 30*time.Millisecond)
	defer cancel()
	if err = m.ConfirmLease(deadline, liveLease()); err == nil {
		t.Fatal("blocked process ignored deadline")
	}
	m.Close()
	select {
	case <-m.Done():
	default:
		t.Fatal("child not reaped")
	}
	if err = m.Tick(ctx); !errors.Is(err, ErrLinkClosed) {
		t.Fatal(err)
	}
	if _, err = m.Next(ctx); !errors.Is(err, ErrLinkClosed) {
		t.Fatal(err)
	}
	active := realMesh(t)
	cancelled, c := context.WithCancel(ctx)
	c()
	if _, err = active.Next(cancelled); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

package gateway

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory"
	"github.com/semaphoreinf/platform/pkg/protocol/sessionpb"
)

type failingSource struct{ failed chan struct{} }

func (s *failingSource) Next(ctx context.Context) (*sessionpb.Envelope, error) {
	select {
	case <-s.failed:
		return nil, errors.New("transport gap")
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestSourceGapIsExplicitAndCannotResume(t *testing.T) {
	ledger := directory.NewMemLedger()
	ctx := context.Background()
	if _, err := ledger.TryBump(ctx, "s", 0, directory.ReasonSessionCreate, "a", "r", time.Now()); err != nil {
		t.Fatal(err)
	}
	source := &failingSource{failed: make(chan struct{})}
	link := NewInMemMesh(8)
	defer link.Close()
	handoffs := 0
	h := NewHub(Config{SourceFailure: func(error) bool { return true }, AuthorizeResume: func(context.Context, string, string) error { return nil }, ManagedResume: func(context.Context, string, directory.Epoch) (directory.Epoch, error) {
		handoffs++
		return directory.Epoch{}, nil
	}}, ledger, func(string) (RunnerLink, RunnerSource) { return link, source }, nil, nil)
	defer h.Close()
	if err := h.Prime(ctx, "s"); err != nil {
		t.Fatal(err)
	}
	sink := &captureSink{}
	h.attachClient(h.stateFor("s"), sink)
	if _, err := h.BindLink("s"); err != nil {
		t.Fatal(err)
	}
	close(source.failed)
	deadline := time.After(time.Second)
	for len(sink.all()) == 0 {
		select {
		case <-deadline:
			t.Fatal("stream failure was silent")
		case <-time.After(time.Millisecond):
		}
	}
	if sink.all()[0].Kind != EventStateLost {
		t.Fatal(sink.all())
	}
	fresh := &captureSink{}
	h.HandleResume(ctx, "s", fresh, &sessionpb.ResumeRequest{SessionId: "s"})
	if handoffs != 0 || fresh.all()[0].Kind != EventStateLost {
		t.Fatal("gapped transport resumed")
	}
}

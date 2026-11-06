package gateway

import (
	"context"
	"errors"
	"testing"

	"github.com/semaphoreinf/platform/pkg/protocol/sessionpb"
)

type receiptLink struct {
	RunnerLink
	seen []*sessionpb.Envelope
	fail error
}

func (l *receiptLink) ConfirmEmission(_ context.Context, env *sessionpb.Envelope) error {
	l.seen = append(l.seen, env)
	return l.fail
}

func TestNativeReceiptsBeforeDeliveryAndReplay(t *testing.T) {
	h, _, mesh := fixture(t, Config{})
	st := h.stateFor("s")
	sink := &captureSink{}
	h.attachClient(st, sink)
	link := &receiptLink{RunnerLink: mesh}
	st.mu.Lock()
	st.link = link
	st.mu.Unlock()
	for _, kind := range []string{"response.listen", "response.output_audio.delta", "response.done"} {
		if err := h.deliver(context.Background(), st, &sessionpb.Envelope{SessionId: "s", LeaseEpoch: 1, Kind: kind}); err != nil {
			t.Fatal(err)
		}
	}
	if len(link.seen) != 3 || len(sink.all()) != 3 {
		t.Fatal("not all native events were receipted")
	}
	for i, e := range link.seen {
		if e.Seq == 0 || e.Kind != sink.all()[i].Kind || e.Seq != sink.all()[i].Seq {
			t.Fatal("receipt identity/stamp mismatch", e)
		}
	}
	link.fail = errors.New("receipt outcome unknown")
	if err := h.deliver(context.Background(), st, &sessionpb.Envelope{SessionId: "s", LeaseEpoch: 1, Kind: "response.listen"}); !errors.Is(err, link.fail) {
		t.Fatal(err)
	}
	if len(sink.all()) != 3 || len(st.replay) != 3 {
		t.Fatal("unconfirmed native output exposed as replayable")
	}
}

func TestClientCannotForgeEngineJournalOrPlaybackControls(t *testing.T) {
	for _, kind := range []string{"session.event_ack", "session.close", "close_session", "close", "audio.playback_ack", "response.output_audio.delta"} {
		if _, _, err := ParseClientFrame("s", []byte(`{"type":"`+kind+`"}`)); err == nil {
			t.Fatal("supervisor control exposed to client", kind)
		}
	}
}

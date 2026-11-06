package gateway

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory"
	"github.com/semaphoreinf/platform/pkg/protocol/sessionpb"
)

func TestManagedResumeReplayAndFailedHandoff(t *testing.T) {
	for _, mode := range []string{"success", "precommit_failure", "postcommit_failure", "invalid_authority", "bad_token", "bad_cursor"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			var ledger *directory.MemLedger
			calls := 0
			cfg := Config{AuthorizeResume: func(_ context.Context, _, token string) error {
				if token != "ok" {
					return errors.New("unauthorized")
				}
				return nil
			}, ManagedResume: func(ctx context.Context, id string, cur directory.Epoch) (directory.Epoch, error) {
				calls++
				if mode == "precommit_failure" {
					return directory.Epoch{}, errors.New("DB unavailable")
				}
				next, err := ledger.TryBump(ctx, id, cur.Epoch, directory.ReasonClientResume, cur.OwnerAgent, cur.OwnerRunner, time.Now())
				if mode == "postcommit_failure" {
					return next, errors.New("runner rebind failed")
				}
				if mode == "invalid_authority" {
					next.OwnerRunner = "wrong"
				}
				return next, err
			}}
			h, l, _ := fixture(t, cfg)
			ledger = l
			st := h.stateFor("s")
			old := &captureSink{}
			h.attachClient(st, old)
			if err := h.deliver(ctx, st, &sessionpb.Envelope{SessionId: "s", LeaseEpoch: 1, Kind: "response.output_audio.delta", PayloadJson: []byte(`{"delta":"AA=="}`)}); err != nil {
				t.Fatal(err)
			}
			original := old.all()[0]
			winner := &captureSink{}
			request := &sessionpb.ResumeRequest{SessionId: "s", ResumeToken: "ok"}
			if mode == "bad_token" {
				request.ResumeToken = "wrong"
			}
			if mode == "bad_cursor" {
				request.LastAckedSeq = 999
			}
			h.HandleResume(ctx, "s", winner, request)
			frames := winner.all()
			if len(frames) == 0 {
				t.Fatal("missing reason-coded reply")
			}
			if mode == "success" {
				if frames[0].Kind != EventResumed {
					t.Fatal(frames)
				}
				if len(frames) < 2 || frames[1].Kind != "response.done" || frames[1].Seq != original.Seq || frames[1].SessionClockNs != original.SessionClockNs || frames[1].LeaseEpoch != 2 {
					t.Fatal("replay identity changed", frames)
				}
				for _, e := range frames {
					if e.Kind == "response.output_audio.delta" {
						t.Fatal("unheard audio redelivered")
					}
				}
				if err := h.ingestClient("s", old, &sessionpb.Envelope{SessionId: "s", Kind: "input_audio_buffer.commit"}, LaneDelta); !errors.Is(err, errDisplaced) {
					t.Fatal("stale client retained input slot", err)
				}
				before := len(winner.all())
				_ = h.deliver(ctx, st, &sessionpb.Envelope{SessionId: "s", LeaseEpoch: 1, Kind: "response.done"})
				if len(winner.all()) != before {
					t.Fatal("old epoch emitted after resume")
				}
			} else {
				for _, e := range frames {
					if e.Kind == EventResumed || e.Kind == "response.output_audio.delta" {
						t.Fatal("failed handoff replayed output")
					}
				}
				if mode != "bad_token" && mode != "bad_cursor" && st.sink != nil {
					t.Fatal("failed handoff left old client attached")
				}
			}
			if (mode == "bad_token" || mode == "bad_cursor") && calls != 0 {
				t.Fatal("invalid resume reached authority")
			}
		})
	}
}

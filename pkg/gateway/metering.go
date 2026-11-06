package gateway

import (
	"context"
	"errors"
	"math"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/semaphoreinf/platform/pkg/protocol/meteringpb"
	"github.com/semaphoreinf/platform/pkg/protocol/sessionpb"
)

func (h *Hub) ingestTick(ctx context.Context, env *sessionpb.Envelope) error {
	tick := &meteringpb.SessionProgress{}
	if err := protojson.Unmarshal(env.PayloadJson, tick); err != nil {
		return err
	}
	if tick.SessionId != env.SessionId || tick.LeaseEpoch != env.LeaseEpoch || tick.SeqStart == 0 || tick.SeqEnd < tick.SeqStart || tick.Value < 0 || math.IsNaN(tick.Value) || math.IsInf(tick.Value, 0) {
		return errors.New("gateway: invalid or unfenced metering tick")
	}
	if h.cfg.MeteringSink == nil {
		return errors.New("gateway: metering sink unavailable")
	}
	tick.GatewayId = h.cfg.GatewayID
	return h.cfg.MeteringSink(ctx, tick)
}

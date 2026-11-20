package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"sync"

	"github.com/coder/websocket"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

var errResidentPlaybackOutput = errors.New("invalid resident playback output")

// The two directions share one prefix pair. Waiting for the client write to finish
// before validating its ACK prevents a fast player from racing the write receipt.
type residentPlayback struct {
	epoch int64
	mu    sync.Mutex
	appcontrol.ResidentPlaybackBoundary
}

// writeText returns whether the message counts as application activity. The runtime
// gets the gateway's validated boundary on the private detach control path.
func (p *residentPlayback) writeText(ctx context.Context, dest *websocket.Conn, side string, data []byte) (bool, error) {
	var head headJSON
	_ = json.Unmarshal(data, &head)
	switch head.Type {
	case appcontrol.PlaybackOutputEvent:
		if side == "client" {
			return false, nil
		}
		var output struct {
			Epoch int64  `json:"attachment_epoch"`
			Seq   uint64 `json:"seq"`
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		if json.Unmarshal(data, &output) != nil || output.Epoch != p.epoch ||
			output.Seq == 0 || output.Seq-1 != p.AcceptedThrough {
			return false, errResidentPlaybackOutput
		}
		if err := dest.Write(ctx, websocket.MessageText, data); err != nil {
			return true, err
		}
		p.AcceptedThrough = output.Seq
		return true, nil
	case EventPlaybackAck:
		if side == "client" {
			p.acknowledge(data)
		}
		return false, nil
	default:
		return true, dest.Write(ctx, websocket.MessageText, data)
	}
}

func (p *residentPlayback) acknowledge(data []byte) {
	var ack struct {
		playbackTail
		Epoch int64 `json:"attachment_epoch"`
	}
	if json.Unmarshal(data, &ack) != nil || ack.Epoch != p.epoch || ack.ChunkStartSeq == 0 ||
		ack.ChunkStartSeq > ack.ChunkEndSeq {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if ack.ChunkStartSeq-1 > p.PlayedThrough || ack.ChunkEndSeq <= p.PlayedThrough ||
		ack.ChunkEndSeq > p.AcceptedThrough {
		return
	}
	p.PlayedThrough = ack.ChunkEndSeq
}

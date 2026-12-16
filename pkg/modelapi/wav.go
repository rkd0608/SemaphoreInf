package modelapi

import (
	"encoding/binary"
	"errors"
	"io"
)

// The speech endpoint requests streaming WAV: PCM16 mono at the catalog rate.
// Parse only a bounded prefix; never buffer the complete audio response.
const maxWAVPrefix = 64 << 10

var errSpeechWAVPayload = errors.New("incomplete speech WAV payload")

type speechWAV struct {
	prefix    []byte
	dataBytes int64
	sized     bool
}

func readSpeechWAV(r io.Reader, rate int) (speechWAV, error) {
	bad := errors.New("invalid speech WAV framing")
	prefix := make([]byte, 12)
	if _, err := io.ReadFull(r, prefix); err != nil {
		return speechWAV{}, bad
	}
	if string(prefix[:4]) != "RIFF" || string(prefix[8:12]) != "WAVE" {
		return speechWAV{}, bad
	}
	riffSize := binary.LittleEndian.Uint32(prefix[4:8])
	formatted := false
	for len(prefix)+8 <= maxWAVPrefix {
		var chunk [8]byte
		if _, err := io.ReadFull(r, chunk[:]); err != nil {
			return speechWAV{}, bad
		}
		prefix = append(prefix, chunk[:]...)
		size := binary.LittleEndian.Uint32(chunk[4:])
		if string(chunk[:4]) == "data" {
			if !formatted {
				return speechWAV{}, bad
			}
			// Streaming engines use zero or maximum-size placeholders until EOF.
			sized := size != 0 && size != 0xffffffff && size != 0x7fffffff
			if sized && (size < 2 || size%2 != 0) {
				return speechWAV{}, bad
			}
			if sized && riffSize != 0 && riffSize != 0xffffffff && riffSize != 0x7fffffff && int64(riffSize) != int64(len(prefix)-8)+int64(size) {
				return speechWAV{}, bad
			}
			return speechWAV{prefix: prefix, dataBytes: int64(size), sized: sized}, nil
		}
		padded := int64(size) + int64(size%2)
		if padded > int64(maxWAVPrefix-len(prefix)) {
			return speechWAV{}, bad
		}
		start := len(prefix)
		prefix = append(prefix, make([]byte, int(padded))...)
		if _, err := io.ReadFull(r, prefix[start:]); err != nil {
			return speechWAV{}, bad
		}
		if string(chunk[:4]) == "fmt " {
			if formatted || size < 16 {
				return speechWAV{}, bad
			}
			f := prefix[start:]
			if binary.LittleEndian.Uint16(f[0:2]) != 1 || binary.LittleEndian.Uint16(f[2:4]) != 1 || binary.LittleEndian.Uint32(f[4:8]) != uint32(rate) || binary.LittleEndian.Uint32(f[8:12]) != uint32(rate*2) || binary.LittleEndian.Uint16(f[12:14]) != 2 || binary.LittleEndian.Uint16(f[14:16]) != 16 {
				return speechWAV{}, bad
			}
			formatted = true
		}
	}
	return speechWAV{}, bad
}

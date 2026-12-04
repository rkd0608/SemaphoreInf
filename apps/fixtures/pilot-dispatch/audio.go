package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"time"
)

const (
	sampleRate  = 16000
	frameTime   = 20 * time.Millisecond
	frameBytes  = 640
	inputFrames = 4
	replyFrames = 8
	maxRounds   = 24
)

type catalog struct {
	tones  map[string][]byte
	digest string
}

func readCatalog(path string) (catalog, error) {
	var result catalog
	f, err := os.Open(path)
	if err != nil {
		return result, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil || len(raw) > 4096 {
		return result, errors.New("catalog exceeds its read bound")
	}
	var frequencies map[string]int
	if err := json.Unmarshal(raw, &frequencies); err != nil {
		return result, err
	}
	keys := []string{"east", "west", "confirm", "east_selected", "west_selected", "east_dispatched", "west_dispatched"}
	if len(frequencies) != len(keys) {
		return result, errors.New("catalog must define exactly the dispatch tones")
	}
	result.tones = make(map[string][]byte, len(keys))
	result.digest = fmt.Sprintf("%x", sha256.Sum256(raw))
	used := make(map[int]bool, len(keys))
	for _, key := range keys {
		frequency := frequencies[key]
		if frequency < 300 || frequency > 3000 || used[frequency] {
			return catalog{}, fmt.Errorf("missing, out-of-range or duplicate frequency for %s", key)
		}
		used[frequency] = true
		pcm := make([]byte, frameBytes)
		for sample := range len(pcm) / 2 {
			phase := 2 * math.Pi * float64(frequency*sample) / sampleRate
			// A tapered envelope makes each separately framed block playable as PCM.
			envelope := math.Sin(math.Pi * float64(sample) / float64(len(pcm)/2-1))
			value := int16(math.Round(10000 * envelope * math.Sin(phase)))
			binary.LittleEndian.PutUint16(pcm[2*sample:], uint16(value))
		}
		result.tones[key] = pcm
	}
	return result, nil
}

func (c catalog) matches(name string, payload []byte) bool {
	// Allow rounding differences between architectures without accepting silence or another tone.
	reference := c.tones[name]
	if len(payload) != frameBytes || len(reference) != frameBytes {
		return false
	}
	for offset := 0; offset < len(payload); offset += 2 {
		actual := int(int16(binary.LittleEndian.Uint16(payload[offset:])))
		expected := int(int16(binary.LittleEndian.Uint16(reference[offset:])))
		if actual < expected-1 || actual > expected+1 {
			return false
		}
	}
	return true
}

func (c catalog) command(pcm []byte) string {
	if len(pcm) != inputFrames*frameBytes {
		return ""
	}
	for _, name := range []string{"east", "west", "confirm"} {
		match := true
		for offset := 0; offset < len(pcm); offset += frameBytes {
			if !c.matches(name, pcm[offset:offset+frameBytes]) {
				match = false
				break
			}
		}
		if match {
			return name
		}
	}
	return ""
}

func decodeJSON(raw []byte, result any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(result); err != nil {
		return err
	}
	if decoder.Decode(new(any)) != io.EOF {
		return errors.New("expected a single JSON object")
	}
	return nil
}

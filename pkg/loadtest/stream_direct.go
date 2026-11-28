package loadtest

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/url"
	"time"
)

// sseCounter counts server-sent "data:" events in a byte stream without parsing payloads
// (the load client stays model-agnostic, ADR-062). Events may split across reads. The
// OpenAI-style "[DONE]" terminator and comment lines are not events. For an OpenAI-compatible
// completion stream with n=1, one event is one decode step, so the rate is tokens per second.
type sseCounter struct {
	pending     []byte
	events      int
	first, last time.Time
	// firstRead counts the events that arrived in the first read carrying any: they share
	// one timestamp, so they span no time and are left out of the rate.
	firstRead int
}

const maxSSELine = 1 << 20

var sseDone = []byte("[DONE]")

func (c *sseCounter) feed(data []byte, now time.Time) {
	c.pending = append(c.pending, data...)
	for {
		i := bytes.IndexByte(c.pending, '\n')
		if i < 0 {
			if len(c.pending) > maxSSELine {
				c.pending = c.pending[:0] // an unbounded line is not an event stream
			}
			return
		}
		line := bytes.TrimRight(c.pending[:i], "\r")
		c.pending = c.pending[i+1:]
		payload, ok := bytes.CutPrefix(line, []byte("data:"))
		if !ok || bytes.Equal(bytes.TrimSpace(payload), sseDone) {
			continue
		}
		if c.events == 0 {
			c.first = now
		}
		if now.Equal(c.first) {
			c.firstRead++
		}
		c.events++
		c.last = now
	}
}

// rate is events per second after the first read: the events that arrived after it, over
// the time from the first read to the last event. nil when no event arrived later.
func (c *sseCounter) rate() *float64 {
	span := c.last.Sub(c.first)
	if c.events <= c.firstRead || span <= 0 {
		return nil
	}
	value := float64(c.events-c.firstRead) / span.Seconds()
	return &value
}

// spanMS is the first-to-last event time in milliseconds; nil when no event arrived later.
func (c *sseCounter) spanMS() *float64 {
	if c.rate() == nil {
		return nil
	}
	value := ms(c.last.Sub(c.first))
	return &value
}

// DirectStreamComparison is the plan-23 Phase 2 direct arm for HTTP streaming: the same
// schedule posted to the raw same-GPU container with no platform credential or session.
type DirectStreamComparison struct {
	ExpectedPairs         int          `json:"expected_pairs"`
	GeneratorBound        bool         `json:"generator_bound"`
	DirectGenerator       Generator    `json:"direct_generator"`
	DirectSessions        []Result     `json:"direct_sessions"`
	TTFTDeltas            []EchoDelta  `json:"ttft_deltas,omitempty"`
	TTFTDeltaDistribution Distribution `json:"platform_minus_direct_ttft_ms"`
}

// directStreamAllowed admits https:// to any host (the raw container of a benchmark) or
// plain http:// to a numeric loopback fixture, as for the gateway itself.
func directStreamAllowed(endpoint *url.URL) bool {
	switch endpoint.Scheme {
	case "https":
		return endpoint.Hostname() != ""
	case "http":
		return net.ParseIP(endpoint.Hostname()).IsLoopback()
	}
	return false
}

func (w Workload) validateDirectStream() error {
	endpoint, err := url.Parse(w.DirectStreamURL)
	if err != nil || !directStreamAllowed(endpoint) ||
		endpoint.User != nil || endpoint.Fragment != "" || endpoint.RawQuery != "" || endpoint.ForceQuery ||
		w.DirectStreamURL == w.GatewayURL {
		return errors.New("workload: direct_stream_url must be a distinct https:// or numeric loopback http:// endpoint with no credentials or query")
	}
	if w.Transport != "http_stream" || !w.Probe.StreamTiming || w.Profile != nil {
		return errors.New("workload: a direct stream comparison requires http_stream with stream_timing and no profile")
	}
	return nil
}

// CompareDirectStream runs the same schedule against the direct streaming endpoint without any
// platform credential and pairs time to first token by index, only when neither generator was
// bound.
func CompareDirectStream(ctx context.Context, w Workload, platform []Result, generator Generator) *DirectStreamComparison {
	if w.DirectStreamURL == "" || w.validateDirectStream() != nil {
		return nil
	}
	direct := w
	direct.GatewayURL, direct.DirectStreamURL, direct.directArm = w.DirectStreamURL, "", true
	directResults, directGenerator := ExecuteStream(ctx, direct, "", nil)
	out := &DirectStreamComparison{
		ExpectedPairs:   w.Sessions,
		GeneratorBound:  generator.GeneratorBound || directGenerator.GeneratorBound,
		DirectGenerator: directGenerator,
		DirectSessions:  directResults,
	}
	if out.GeneratorBound {
		return out
	}
	byIndex := make(map[int]float64, len(directResults))
	for _, r := range directResults {
		if r.Outcome == OutcomeOK && r.Attempt == 1 && r.Timing != nil && r.Timing.TTFTMS != nil {
			byIndex[r.Index] = *r.Timing.TTFTMS
		}
	}
	var deltas []float64
	for _, r := range platform {
		base, ok := byIndex[r.Index]
		if !ok || r.Outcome != OutcomeOK || r.Timing == nil || r.Timing.TTFTMS == nil || r.Attempt != 1 {
			continue
		}
		proxied := *r.Timing.TTFTMS
		out.TTFTDeltas = append(out.TTFTDeltas, EchoDelta{r.Index, proxied, base, proxied - base})
		deltas = append(deltas, proxied-base)
	}
	out.TTFTDeltaDistribution = distribution(deltas)
	return out
}

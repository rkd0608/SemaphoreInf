package loadtest

import (
	"context"
	"errors"
	"net"
	"net/url"
)

// Timing contains client observations in milliseconds. A nil sample was not observed.
type Timing struct {
	WebSocketPeerRTTMS *float64 `json:"websocket_peer_rtt_ms,omitempty"`
	MatchedEchoMS      *float64 `json:"matched_echo_ms,omitempty"`
	ICEPairRTTMS       *float64 `json:"ice_pair_rtt_ms,omitempty"`
	FrameIntervalMS    *float64 `json:"presented_frame_interval_mean_ms,omitempty"`
	// TTFTMS is an http_stream session's request send to first matched chunk.
	TTFTMS *float64 `json:"ttft_ms,omitempty"`
	// StreamEvents counts server-sent data events; StreamEventsPerS spans first to last.
	StreamEvents     int      `json:"stream_events,omitempty"`
	StreamEventsPerS *float64 `json:"stream_events_per_s,omitempty"`
	StreamSpanMS     *float64 `json:"stream_span_ms,omitempty"`
	// Glass-to-glass (Probe.GlassToGlass): the burned-in generation clock to the browser's
	// expected display time of each decoded frame, per session.
	GlassToGlassP50MS *float64 `json:"glass_to_glass_p50_ms,omitempty"`
	GlassToGlassP95MS *float64 `json:"glass_to_glass_p95_ms,omitempty"`
	GlassToGlassP99MS *float64 `json:"glass_to_glass_p99_ms,omitempty"`
	GlassToGlassMaxMS *float64 `json:"glass_to_glass_max_ms,omitempty"`
	// GlassFrames counts decoded frames with a readable stamp; GlassCounterGaps counts frames
	// the stamp counter shows were generated but never displayed.
	GlassFrames      int `json:"glass_frames,omitempty"`
	GlassCounterGaps int `json:"glass_counter_gaps,omitempty"`
}

// TimingSummary keeps unlike clocks and protocol phases in separate distributions.
type TimingSummary struct {
	WebSocketPeerRTT Distribution `json:"websocket_peer_rtt_ms"`
	MatchedEcho      Distribution `json:"matched_echo_ms"`
	ICEPairRTT       Distribution `json:"ice_pair_rtt_ms"`
	FrameInterval    Distribution `json:"presented_frame_interval_mean_ms"`
	ReconnectUseful  Distribution `json:"fresh_reconnect_request_to_useful_ms"`
	TTFT             Distribution `json:"ttft_ms"`
	StreamEventsPerS Distribution `json:"stream_events_per_s"`
	// GlassToGlassP50 and GlassToGlassP95 are distributions of each session's glass-to-glass
	// median and 95th percentile.
	GlassToGlassP50 Distribution `json:"glass_to_glass_p50_ms"`
	GlassToGlassP95 Distribution `json:"glass_to_glass_p95_ms"`
	// ServerSetup is the gateway's reported setup stages, one distribution per stage
	// (plan 24 A1), when the gateway answered with them.
	ServerSetup map[string]Distribution `json:"server_setup_ms,omitempty"`
}

func summarizeTiming(results []Result) *TimingSummary {
	var ping, echo, ice, frame, reconnect, ttft, rate, glass50, glass95 []float64
	setup := map[string][]float64{}
	for _, r := range results {
		for stage, value := range r.ServerSetupMS {
			setup[stage] = append(setup[stage], value)
		}
		if r.Timing != nil {
			for _, sample := range []struct {
				value *float64
				dst   *[]float64
			}{
				{r.Timing.WebSocketPeerRTTMS, &ping},
				{r.Timing.MatchedEchoMS, &echo},
				{r.Timing.ICEPairRTTMS, &ice},
				{r.Timing.FrameIntervalMS, &frame},
				{r.Timing.TTFTMS, &ttft},
				{r.Timing.StreamEventsPerS, &rate},
				{r.Timing.GlassToGlassP50MS, &glass50},
				{r.Timing.GlassToGlassP95MS, &glass95},
			} {
				if sample.value != nil {
					*sample.dst = append(*sample.dst, *sample.value)
				}
			}
		}
		if r.ReplacementOf != "" && !r.RequestedAt.IsZero() && !r.FirstMediaAt.IsZero() && !r.FirstMediaAt.Before(r.RequestedAt) {
			reconnect = append(reconnect, ms(r.FirstMediaAt.Sub(r.RequestedAt)))
		}
	}
	if len(ping)+len(echo)+len(ice)+len(frame)+len(reconnect)+len(ttft)+len(rate)+len(glass50)+len(glass95)+len(setup) == 0 {
		return nil
	}
	out := &TimingSummary{
		WebSocketPeerRTT: distribution(ping), MatchedEcho: distribution(echo), ICEPairRTT: distribution(ice),
		FrameInterval: distribution(frame), ReconnectUseful: distribution(reconnect),
		TTFT: distribution(ttft), StreamEventsPerS: distribution(rate),
		GlassToGlassP50: distribution(glass50), GlassToGlassP95: distribution(glass95),
	}
	if len(setup) > 0 {
		out.ServerSetup = make(map[string]Distribution, len(setup))
		for stage, values := range setup {
			out.ServerSetup[stage] = distribution(values)
		}
	}
	return out
}

// EchoDelta is the platform client's matched echo RTT minus the direct client's RTT
// at the same seeded arrival index. It is signed and includes both runs' variability.
type EchoDelta struct {
	Index      int     `json:"index"`
	PlatformMS float64 `json:"platform_ms"`
	DirectMS   float64 `json:"direct_ms"`
	DeltaMS    float64 `json:"delta_ms"`
}

type DirectWebSocketComparison struct {
	ExpectedPairs     int          `json:"expected_pairs"`
	GeneratorBound    bool         `json:"generator_bound"`
	DirectGenerator   Generator    `json:"direct_generator"`
	DirectSessions    []Result     `json:"direct_sessions"`
	MatchedEchoDeltas []EchoDelta  `json:"matched_echo_deltas,omitempty"`
	DeltaDistribution Distribution `json:"platform_minus_direct_echo_ms"`
}

// directEndpointAllowed admits the same transports a gateway may use: wss:// to any host (the
// raw same-GPU container of a benchmark, plan 23) or plain ws:// to a numeric loopback fixture.
func directEndpointAllowed(endpoint *url.URL) bool {
	switch endpoint.Scheme {
	case "wss":
		return endpoint.Hostname() != ""
	case "ws":
		return net.ParseIP(endpoint.Hostname()).IsLoopback()
	}
	return false
}

func (w Workload) validateDirectWebSocket() error {
	endpoint, err := url.Parse(w.DirectWebSocketURL)
	if err != nil || !directEndpointAllowed(endpoint) ||
		endpoint.User != nil || endpoint.Fragment != "" || endpoint.RawQuery != "" || endpoint.ForceQuery ||
		w.DirectWebSocketURL == w.GatewayURL {
		return errors.New("workload: direct_websocket_url must be a distinct wss:// or numeric loopback ws:// endpoint with no credentials or query")
	}
	if w.Transport == "webrtc" || !w.Probe.EchoTiming || w.Profile == nil ||
		w.Profile.AbandonPercent != 0 || w.Profile.ReconnectPercent != 0 {
		return errors.New("workload: direct WebSocket comparison requires echo_timing and a seeded profile without disconnects")
	}
	return nil
}

// CompareDirectWebSocket runs the same schedule against a direct echo endpoint (a local
// fixture, or a benchmark's raw same-GPU container over wss) without any platform credential.
// It reports per-index differences only when neither generator was bound.
func CompareDirectWebSocket(ctx context.Context, w Workload, platform []Result, generator Generator) *DirectWebSocketComparison {
	if w.DirectWebSocketURL == "" || w.validateDirectWebSocket() != nil {
		return nil
	}
	direct := w
	direct.GatewayURL, direct.DirectWebSocketURL = w.DirectWebSocketURL, ""
	directResults, directGenerator := Execute(ctx, direct, "", nil)
	out := &DirectWebSocketComparison{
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
		if r.Outcome == OutcomeOK && r.Timing != nil && r.Timing.MatchedEchoMS != nil {
			byIndex[r.Index] = *r.Timing.MatchedEchoMS
		}
	}
	var deltas []float64
	for _, r := range platform {
		base, ok := byIndex[r.Index]
		if !ok || r.Outcome != OutcomeOK || r.Timing == nil || r.Timing.MatchedEchoMS == nil || r.Attempt != 1 {
			continue
		}
		proxied := *r.Timing.MatchedEchoMS
		delta := proxied - base
		out.MatchedEchoDeltas = append(out.MatchedEchoDeltas, EchoDelta{r.Index, proxied, base, delta})
		deltas = append(deltas, delta)
	}
	out.DeltaDistribution = distribution(deltas)
	return out
}

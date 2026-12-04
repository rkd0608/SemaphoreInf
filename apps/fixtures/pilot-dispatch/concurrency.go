package main

import (
	"fmt"
	"math"
	"sort"
	"time"
)

type concurrencyBudget struct {
	Slots          int     `json:"slots"`
	OfferToAudioMS int     `json:"offer_to_audio_ms"`
	TurnToAudioMS  int     `json:"turn_to_audio_ms"`
	FrameGapMS     int     `json:"frame_gap_ms"`
	MinUsefulShare float64 `json:"min_useful_share"`
}

func (b *concurrencyBudget) valid() bool {
	return b == nil || (b.Slots >= 1 && b.Slots <= 64 && b.OfferToAudioMS >= 1 &&
		b.TurnToAudioMS >= 1 && b.FrameGapMS >= 1 && b.MinUsefulShare > 0 && b.MinUsefulShare <= 1)
}

type distribution struct {
	Count int     `json:"count"`
	P50   float64 `json:"p50"`
	P95   float64 `json:"p95"`
	P99   float64 `json:"p99"`
	Max   float64 `json:"max"`
}

func summarize(samples []float64) *distribution {
	if len(samples) == 0 {
		return nil
	}
	sort.Float64s(samples)
	at := func(q float64) float64 { return samples[int(math.Ceil(q*float64(len(samples))))-1] }
	return &distribution{Count: len(samples), P50: at(.5), P95: at(.95), P99: at(.99), Max: samples[len(samples)-1]}
}

type concurrencyMetrics struct {
	Offers             int                `json:"offers"`
	Outcomes           map[string]int     `json:"outcomes"`
	PeakInFlight       int                `json:"peak_in_flight"`
	PeakPending        int                `json:"peak_pending_admission"`
	PeakConnected      int                `json:"peak_connected"`
	PeakReplyStreams   int                `json:"peak_reply_streams"`
	OfferedPerSecond   float64            `json:"offered_per_second"`
	ServedPerSecond    float64            `json:"served_per_second"`
	AdmissionMS        *distribution      `json:"request_to_admission_ms,omitempty"`
	OfferToAudioMS     *distribution      `json:"offer_to_first_audio_ms,omitempty"`
	TurnToAudioMS      *distribution      `json:"turn_to_first_audio_ms,omitempty"`
	TurnMaxFrameGapMS  *distribution      `json:"per_turn_max_frame_gap_ms,omitempty"`
	ArrivalLatenessMS  *distribution      `json:"arrival_lateness_ms,omitempty"`
	Budget             *concurrencyBudget `json:"budget,omitempty"`
	ServedWithinBudget *int               `json:"served_within_budget,omitempty"`
	WithinBudget       *bool              `json:"within_budget,omitempty"`
}

type concurrencyEdge struct {
	at    time.Time
	delta int
}

func addWindow(edges []concurrencyEdge, start, end time.Time) []concurrencyEdge {
	if start.IsZero() || !start.Before(end) {
		return edges
	}
	return append(edges, concurrencyEdge{start, 1}, concurrencyEdge{end, -1})
}

func peak(edges []concurrencyEdge) int {
	sort.Slice(edges, func(i, j int) bool {
		if edges[i].at.Equal(edges[j].at) {
			return edges[i].delta < edges[j].delta
		}
		return edges[i].at.Before(edges[j].at)
	})
	var active, highest int
	for _, edge := range edges {
		active += edge.delta
		highest = max(active, highest)
	}
	return highest
}

func measureConcurrency(rows []observation, budget *concurrencyBudget) concurrencyMetrics {
	m := concurrencyMetrics{Offers: len(rows), Outcomes: make(map[string]int), Budget: budget}
	var inFlight, pending, connected, streaming []concurrencyEdge
	var admissions, offerAudio, turnAudio, gaps, late []float64
	var start, end time.Time
	within, offered := 0, 0
	for _, row := range rows {
		m.Outcomes[row.Outcome]++
		if start.IsZero() || row.ScheduledAt.Before(start) {
			start = row.ScheduledAt
		}
		if row.EndedAt.After(end) {
			end = row.EndedAt
		}
		if !row.StartedAt.IsZero() {
			offered++
			late = append(late, row.ArrivalLateMS)
			inFlight = addWindow(inFlight, row.StartedAt, row.EndedAt)
			if row.AdmittedAt.IsZero() {
				pending = addWindow(pending, row.StartedAt, row.EndedAt)
			} else {
				pending = addWindow(pending, row.StartedAt, row.AdmittedAt)
				admissions = append(admissions, milliseconds(row.AdmittedAt.Sub(row.StartedAt)))
			}
		}
		connected = addWindow(connected, row.AdmittedAt, row.EndedAt)
		ok := budget != nil && row.Outcome == "served" && row.OfferToAudioMS != nil &&
			*row.OfferToAudioMS <= float64(budget.OfferToAudioMS)
		for _, turn := range row.Turns {
			streaming = addWindow(streaming, turn.FirstAudio, turn.ReplyEndedAt)
			if row.Outcome == "served" && turn.Complete {
				turnAudio = append(turnAudio, turn.FirstAudioMS)
				gaps = append(gaps, turn.MaxFrameGapMS)
			}
			if ok && (!turn.Complete || turn.FirstAudioMS > float64(budget.TurnToAudioMS) ||
				turn.MaxFrameGapMS > float64(budget.FrameGapMS)) {
				ok = false
			}
		}
		if row.Outcome == "served" && row.OfferToAudioMS != nil {
			offerAudio = append(offerAudio, *row.OfferToAudioMS)
		}
		if ok {
			within++
		}
	}
	elapsed := end.Sub(start).Seconds()
	if elapsed > 0 {
		m.OfferedPerSecond = float64(offered) / elapsed
		m.ServedPerSecond = float64(m.Outcomes["served"]) / elapsed
	}
	m.PeakInFlight, m.PeakPending, m.PeakConnected, m.PeakReplyStreams = peak(inFlight), peak(pending), peak(connected), peak(streaming)
	m.AdmissionMS, m.OfferToAudioMS, m.TurnToAudioMS = summarize(admissions), summarize(offerAudio), summarize(turnAudio)
	m.TurnMaxFrameGapMS, m.ArrivalLatenessMS = summarize(gaps), summarize(late)
	if budget != nil {
		passed := len(rows) > 0 && m.PeakConnected == budget.Slots && float64(within)/float64(len(rows)) >= budget.MinUsefulShare
		m.WithinBudget, m.ServedWithinBudget = &passed, &within
	}
	return m
}

// fixedCohort offers one session per warm slot in each open-loop wave. Repeated
// turns keep media active while calls overlap. Waves leave time for the reuse arm
// to settle before the next arrival.
func fixedCohort(slots, waves int) trace {
	t := trace{
		MaxLatenessMS: 25,
		Budget:        &concurrencyBudget{Slots: slots, OfferToAudioMS: 2000, TurnToAudioMS: 250, FrameGapMS: 100, MinUsefulShare: .95},
	}
	for wave := range waves {
		for slot := range slots {
			t.Offers = append(t.Offers, offer{
				ID: fmt.Sprintf("wave-%02d-slot-%02d", wave+1, slot+1), AtMS: wave * 5000,
				Route: []string{"east", "west"}[(wave+slot)%2], WaitMS: 4000,
				Rounds: 8, Direct: "served", Managed: "served",
			})
		}
	}
	return t
}

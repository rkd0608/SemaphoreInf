package main

import (
	"fmt"
	"strings"

	"github.com/semaphoreinf/platform/cmd/sema-app/term"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// latestStart is the most recent worker start the status carries, with its worker.
func latestStart(runtime *appdir.OrgAppRuntime) (string, *appdir.StartTimeline) {
	if runtime == nil {
		return "", nil
	}
	var worker string
	var latest *appdir.StartTimeline
	for _, a := range runtime.Allocations {
		if a.Start != nil && (latest == nil || a.Start.StartedAt.After(latest.StartedAt)) {
			worker, latest = a.AllocationID, a.Start
		}
	}
	return worker, latest
}

// startTimelineLines shows how long each phase of the latest worker start took (ADR-150), so
// a slow phase is plain without reading raw events. Phases can overlap: the image pull runs
// beside the weight download.
func startTimelineLines(m term.Mode, runtime *appdir.OrgAppRuntime) []string {
	worker, start := latestStart(runtime)
	if start == nil || len(start.Phases) == 0 {
		return nil
	}
	head := "Last worker start " + short(worker, 12)
	switch {
	case start.AdmittableSeconds != nil:
		head += " · serving after " + stepTime(*start.AdmittableSeconds)
	case start.ReadySeconds != nil:
		head += " · ready after " + stepTime(*start.ReadySeconds)
	default:
		head += " · still starting"
	}
	table := term.Table{Headers: []string{"PHASE", "AT", "TOOK", "NOTE"}}
	for _, p := range start.Phases {
		took, tone := "running", term.ToneAmber
		if p.Seconds != nil {
			took, tone = stepTime(*p.Seconds), term.ToneText
		}
		if p.Failed {
			tone = term.ToneRed
		}
		table.Rows = append(table.Rows, []term.Cell{
			term.TextCell(strings.ReplaceAll(p.Name, "_", " ")), {Text: stepTime(p.StartSeconds), Tone: term.ToneDim},
			{Text: took, Tone: tone}, {Text: phaseNote(p), Tone: term.ToneDim},
		})
	}
	return append([]string{"  " + m.Paint(term.ToneMuted, m.Text(head))}, m.RenderTable(table)...)
}

func phaseNote(p appdir.TimelinePhase) string {
	switch {
	case p.Failed:
		return "failed; the replica pulls it itself"
	case p.Name == appdir.PhaseWeights && p.Bytes > 0 && p.Seconds != nil && *p.Seconds > 0:
		return fmt.Sprintf("%s GB at %.0f MB/s", gigabytes(p.Bytes), float64(p.Bytes)/1e6 / *p.Seconds)
	case p.Name == appdir.PhaseImagePull:
		return "beside the weights"
	case p.Name == appdir.PhaseImagePullWait:
		return "waited for that pull"
	}
	return ""
}

// stepTime is a phase length: "0.4s", "48s", "9m44s".
func stepTime(seconds float64) string {
	switch {
	case seconds < 10:
		return fmt.Sprintf("%.1fs", seconds)
	case seconds < 60:
		return fmt.Sprintf("%.0fs", seconds)
	default:
		s := int(seconds + 0.5)
		return fmt.Sprintf("%dm%02ds", s/60, s%60)
	}
}

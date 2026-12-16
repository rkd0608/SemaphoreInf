package main

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/semaphoreinf/platform/cmd/sema-app/term"
	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

func init() {
	registerScreens(map[string]screen{
		"app usage":       usageScreen,
		"app diagnostics": diagnosticsScreen,
		"app logs":        replicaLogsScreen,
		"session grant":   sessionGrantScreen,
		"session end":     sessionEndScreen,
	})
}

// usageScreen draws either the per-app totals (GET …/usage) or a settled window export
// (GET …/usage/report) as a bar per day.
func usageScreen(m term.Mode, data json.RawMessage, now time.Time) ([]string, bool) {
	var report appdir.OrgUsageReport
	if decode(data, &report) && !report.From.IsZero() && report.Sessions != nil {
		return usageReportScreen(m, report), true
	}
	var page appdir.OrgUsagePage
	if !decode(data, &page) || page.Apps == nil {
		return nil, false
	}
	lines := []string{m.Header("Usage", "settled sessions"), ""}
	if len(page.Apps) == 0 {
		return append(lines, "  "+m.Paint(term.ToneMuted, "No settled sessions yet.")), true
	}
	table := term.Table{Headers: []string{"APP", "SESSIONS", "SESSION-MINUTES"}}
	sessions, total := 0, 0.0
	for _, a := range page.Apps {
		table.Rows = append(table.Rows, []term.Cell{term.TextCell(a.App), term.TextCell(thousands(a.Sessions)), term.TextCell(minutes(a.SessionMinutes))})
		sessions += a.Sessions
		total += a.SessionMinutes
	}
	lines = append(lines, m.RenderTable(table)...)
	lines = append(lines, "", "  "+m.Paint(term.ToneDim, "total")+"   "+m.Bold(m.Paint(term.ToneText, minutes(total)))+m.Paint(term.ToneDim, m.Text(" · "))+m.Paint(term.ToneText, plural(sessions, "session")))
	if page.NextAfter != "" {
		lines = append(lines, m.Next("sema-app app usage --after "+page.NextAfter, "more apps; the total covers this page"))
	}
	return append(lines, m.Next("sema-app app usage --from DATE --to DATE --csv", "settled export for billing")), true
}

func usageReportScreen(m term.Mode, r appdir.OrgUsageReport) []string {
	subject := r.From.Local().Format("Jan 2") + m.Text(" – ") + r.To.Local().Format("Jan 2")
	if r.App != "" {
		subject = r.App + m.Text(" · ") + subject
	}
	lines := []string{m.Header("Usage", subject), ""}
	type day struct {
		date     string
		minutes  float64
		sessions int
	}
	days := map[string]*day{}
	for _, s := range r.Sessions {
		key := s.EndedAt.Local().Format("2006-01-02")
		if days[key] == nil {
			days[key] = &day{date: s.EndedAt.Local().Format("Jan 2")}
		}
		days[key].minutes += s.SessionMinutes
		days[key].sessions++
	}
	keys := make([]string, 0, len(days))
	peak := 0.0
	for k, d := range days {
		keys = append(keys, k)
		peak = max(peak, d.minutes)
	}
	sort.Strings(keys)
	bar := "#"
	if m.Unicode {
		bar = "▇"
	}
	for _, k := range keys {
		d := days[k]
		width := 0
		if peak > 0 {
			width = max(1, int(d.minutes/peak*28+0.5))
		}
		lines = append(lines, fmt.Sprintf("  %s  %s%s  %10s  %s",
			m.Paint(term.ToneDim, fmt.Sprintf("%-6s", d.date)), m.Paint(term.ToneAmber, strings.Repeat(bar, width)), strings.Repeat(" ", 28-width),
			m.Paint(term.ToneText, minutes(d.minutes)), m.Paint(term.ToneMuted, plural(d.sessions, "session"))))
	}
	if len(keys) == 0 {
		lines = append(lines, "  "+m.Paint(term.ToneMuted, "No sessions ended in this window."))
	}
	lines = append(lines, "", "  "+m.Paint(term.ToneDim, "total")+"   "+m.Bold(m.Paint(term.ToneText, minutes(r.SessionMinutes)))+
		m.Paint(term.ToneDim, m.Text(" · "))+m.Paint(term.ToneText, plural(r.SessionCount, "session")))
	if r.UnconnectedCount > 0 {
		lines = append(lines, "  "+m.Paint(term.ToneDim, m.Text(plural(r.UnconnectedCount, "admission")+" never connected · not billed")))
	}
	if r.NextCursor != "" {
		lines = append(lines, "  "+m.Paint(term.ToneAmber, "Bars show this page of sessions only; the total covers the whole window."),
			m.Next("sema-app app usage --from … --to … --csv", "every session in the window"))
	}
	return lines
}

// startupOrder is the order a worker goes through starting; a failure at one phase means
// the phases before it passed.
var startupOrder = []appcontrol.StartupPhase{
	appcontrol.StartupSpec, appcontrol.StartupPull, appcontrol.StartupConfigure, appcontrol.StartupArtifacts,
	appcontrol.StartupSecrets, appcontrol.StartupCreate, appcontrol.StartupImage, appcontrol.StartupMount,
	appcontrol.StartupApplication, appcontrol.StartupWarmup,
}

// likelyCause names what a failure at each phase usually means and what to try. It is keyed
// by the platform's fixed phase codes, never by the app's own text.
var likelyCause = map[string][2]string{
	string(appcontrol.StartupSpec):        {"the app.json the revision was built from is not valid", "sema-app validate"},
	string(appcontrol.StartupPull):        {"the worker could not pull the image", "check the image reference and that the registry is reachable"},
	string(appcontrol.StartupConfigure):   {"the worker could not be configured for this app", "sema-app app diagnostics --text for the platform's events"},
	string(appcontrol.StartupArtifacts):   {"the weights did not match their manifest", "upload them again with sema-app artifact upload"},
	string(appcontrol.StartupSecrets):     {"a pinned secret version could not be delivered", "sema-app org-secret create, then deploy again"},
	string(appcontrol.StartupCreate):      {"the container could not be created", "check the image's platform and entrypoint"},
	string(appcontrol.StartupImage):       {"the running image is not the one the revision names", "deploy again; the image is pinned by digest"},
	string(appcontrol.StartupMount):       {"the weights were not mounted where app.json says", "check artifacts.mount_path in app.json"},
	string(appcontrol.StartupApplication): {"the app exited or never passed its health check", "sema-app app logs --follow"},
	string(appcontrol.StartupWarmup):      {"the app started but its warm-up did not finish in time", "raise the startup timeout in app.json, or speed up loading"},
}

func diagnosticsScreen(m term.Mode, data json.RawMessage, now time.Time) ([]string, bool) {
	var d appdir.AppDiagnostics
	if !decode(data, &d) || d.App == "" {
		return nil, false
	}
	lines := []string{m.Header("Diagnostics", d.App), ""}
	if len(d.Failures) == 0 {
		lines = append(lines, "  "+m.Glyph(term.GlyphDone)+" "+m.Paint(term.ToneText, "No failed starts or recycles recorded."))
	}
	failures := append([]appdir.DiagnosticFailure(nil), d.Failures...)
	sort.SliceStable(failures, func(i, j int) bool { return failures[i].At.After(failures[j].At) })
	seen := map[string]bool{}
	for _, f := range failures {
		if seen[f.Replica] || len(seen) == 3 {
			continue
		}
		seen[f.Replica] = true
		lines = append(lines, "  "+m.Paint(workerTone(f.Replica), short(f.Replica, 12))+"  "+m.State(term.ToneRed, f.Kind+" failed", false)+"  "+m.Paint(term.ToneDim, ago(f.At, now)))
		lines = append(lines, phaseChecklist(m, f)...)
		lines = append(lines, "")
	}
	if len(failures) > 0 {
		if cause, ok := likelyCause[failures[0].Phase]; ok {
			lines = append(lines, "  "+m.Paint(term.ToneAmber, "Likely")+"  "+m.Paint(term.ToneText, cause[0]+"."),
				"  "+m.Paint(term.ToneAmber, "Try   ")+"  "+m.Paint(term.ToneText, cause[1]))
		}
	}
	if n := len(d.Events); n > 0 {
		lines = append(lines, "", "  "+m.Paint(term.ToneDim, fmt.Sprintf("Recent platform events (%d of %d)", min(n, 6), n)))
		for _, e := range d.Events[max(0, n-6):] {
			lines = append(lines, "  "+m.Paint(term.ToneDim, e.At.Local().Format("15:04:05"))+"  "+m.Paint(workerTone(e.Replica), m.Fit(short(e.Replica, 12), 12))+"  "+m.Paint(term.ToneMuted, e.Kind+" "+e.Name))
		}
	}
	return lines, true
}

func phaseChecklist(m term.Mode, f appdir.DiagnosticFailure) []string {
	at := -1
	for i, p := range startupOrder {
		if string(p) == f.Phase {
			at = i
		}
	}
	reason := inert(m, f.Reason)
	if at < 0 { // a recycle step or a phase this CLI does not know: report it as it came
		return []string{"    " + m.Glyph(term.GlyphFail) + " " + m.Paint(term.ToneText, fmt.Sprintf("%-22s", strings.ReplaceAll(f.Phase, "_", " "))) + m.Paint(term.ToneMuted, reason)}
	}
	phase := func(i int) string { return strings.ReplaceAll(string(startupOrder[i]), "_", " ") }
	var out []string
	switch {
	case at == 1:
		out = append(out, "    "+m.Glyph(term.GlyphDone)+" "+m.Paint(term.ToneMuted, phase(0)))
	case at > 1:
		out = append(out, "    "+m.Glyph(term.GlyphDone)+" "+m.Paint(term.ToneMuted, m.Text(fmt.Sprintf("%d phases passed: %s → %s", at, phase(0), phase(at-1)))))
	}
	out = append(out, "    "+m.Glyph(term.GlyphFail)+" "+m.Paint(term.ToneText, fmt.Sprintf("%-22s", phase(at)))+m.Paint(term.ToneError, m.Fit(reason, term.Width-30)))
	if at+1 < len(startupOrder) {
		out = append(out, "    "+m.Paint(term.ToneDim, m.Text("○ not reached: ")+phase(at+1)))
	}
	return out
}

func replicaLogsScreen(m term.Mode, data json.RawMessage, now time.Time) ([]string, bool) {
	var logs []appdir.ReplicaLog
	if !decode(data, &logs) || logs == nil {
		return nil, false
	}
	lines := []string{m.Header("logs", "last output per worker"), ""}
	if len(logs) == 0 {
		return append(lines, "  "+m.Paint(term.ToneMuted, "No worker has written output yet.")), true
	}
	for _, l := range logs {
		lines = append(lines, "  "+m.Paint(workerTone(l.ReplicaID), short(l.ReplicaID, 12))+"  "+m.Paint(term.ToneMuted, l.State)+"  "+m.Paint(term.ToneDim, ago(l.UpdatedAt, now)))
		for _, text := range strings.Split(strings.TrimRight(l.Tail, "\n"), "\n") {
			lines = append(lines, "    "+inert(m, text))
		}
		lines = append(lines, "")
	}
	return append(lines, m.Next("sema-app app logs --follow", "stream new output as it is written")), true
}

func sessionGrantScreen(m term.Mode, data json.RawMessage, now time.Time) ([]string, bool) {
	var g appdir.SessionGrant
	if !decode(data, &g) || g.Token == "" {
		return nil, false
	}
	limit := "no session limit"
	if g.MaxDuration > 0 {
		limit = "session up to " + minutes(float64(g.MaxDuration)/60)
	}
	lines := []string{m.Header("Session grant", ""), "", "  " + m.Bold(m.Paint(term.ToneAmber, g.Token)), ""}
	return append(lines, m.RenderCard([]term.Field{
		{Label: "Expires", Value: m.Paint(term.ToneText, until(g.ExpiresAt, now)) + m.Paint(term.ToneDim, " · one use · "+limit)},
		{Label: "Browser", Value: m.Paint(term.ToneMuted, "WebSocket subprotocol sema-grant.<token>")},
	})...), true
}

func sessionEndScreen(m term.Mode, data json.RawMessage, now time.Time) ([]string, bool) {
	var e appdir.OrgSessionEnd
	if !decode(data, &e) || e.SessionID == "" || e.Phase == "" {
		return nil, false
	}
	lines := []string{m.Header("end", short(e.SessionID, 12)), ""}
	requested := ""
	if e.RequestedAt != nil {
		requested = ago(*e.RequestedAt, now)
	}
	lines = append(lines, m.Render(term.Step{Glyph: term.GlyphDone, Label: "Requested", Detail: requested}))
	if e.EndedAt == nil {
		return append(lines, m.Render(term.Step{Glyph: term.GlyphActive, Label: "Ending", Detail: "the session is closing"}),
			m.Next("sema-app session end --wait 30s …", "wait for it to finish")), true
	}
	ended := strings.ReplaceAll(e.EndReason, "_", " ")
	lines = append(lines, m.Render(term.Step{Glyph: term.GlyphDone, Label: "Ended", Detail: ended + " · " + ago(*e.EndedAt, now)}))
	switch {
	case e.Phase == "ending":
		lines = append(lines, m.Render(term.Step{Glyph: term.GlyphActive, Label: "Releasing relay", Detail: "media relay still closing"}))
	case e.SessionMinutes != nil:
		lines = append(lines, m.Render(term.Step{Glyph: term.GlyphDone, Label: "Settled", Detail: minutes(*e.SessionMinutes) + " recorded"}))
	default:
		lines = append(lines, m.Render(term.Step{Glyph: term.GlyphDone, Label: "Settled", Detail: "no usage: the session never connected"}))
	}
	return lines, true
}

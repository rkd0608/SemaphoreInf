package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/semaphoreinf/platform/cmd/sema-app/term"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

func init() {
	registerScreens(map[string]screen{
		"app list":    appListScreen,
		"app status":  appStatusScreen,
		"app pause":   trafficScreen("Paused", "new sessions are refused; open ones continue"),
		"app resume":  trafficScreen("Resumed", "admitting new sessions"),
		"app suspend": trafficScreen("Suspending", "open sessions finish, then workers stop"),
		"app drain":   drainScreen,
		"app replace": replaceScreen,
	})
}

// screenFor names the screen for an app command, or "" where the raw reply is the output
// (a CSV export, the plain-text diagnostics view).
func screenFor(command, verb string, csv, text bool) string {
	if csv || text {
		return ""
	}
	return command + " " + verb
}

// appPhase is the one-word state of an app, its tone, and whether it is running.
func appPhase(a appdir.OrgAppStatus) (string, term.Tone, bool) {
	if a.DesiredRevision != "" && a.ActiveRevision != a.DesiredRevision && a.State != "deleted" {
		return "deploying", term.ToneAmber, true
	}
	switch a.TrafficPhase {
	case "serving":
		return "serving", term.ToneGreen, true
	case "warming":
		return "warming", term.ToneAmber, true
	case "draining":
		return "draining", term.ToneAmber, true
	case "cleanup_pending":
		return "cleaning up", term.ToneAmber, true
	case "paused":
		return "paused", term.ToneBlue, false
	case "suspended":
		return "suspended", term.ToneDim, false
	case "deleted":
		return "deleted", term.ToneDim, false
	case "":
		return a.State, term.ToneMuted, false
	}
	return strings.ReplaceAll(a.TrafficPhase, "_", " "), term.ToneMuted, false
}

func revisionLabel(m term.Mode, a appdir.OrgAppStatus) string {
	switch {
	case a.ActiveRevision == "" && a.DesiredRevision == "":
		return "–"
	case a.ActiveRevision == a.DesiredRevision || a.DesiredRevision == "":
		return short(a.ActiveRevision, 12)
	case a.ActiveRevision == "":
		return m.Text("– → " + short(a.DesiredRevision, 12))
	}
	return m.Text(short(a.ActiveRevision, 12) + " → " + short(a.DesiredRevision, 12))
}

func appListScreen(m term.Mode, data json.RawMessage, _ time.Time) ([]string, bool) {
	var page appdir.OrgAppPage
	if !decode(data, &page) || page.Apps == nil {
		return nil, false
	}
	lines := []string{m.Header("Apps", plural(len(page.Apps), "app")), ""}
	if len(page.Apps) == 0 {
		return append(lines, "  "+m.Paint(term.ToneMuted, "No apps yet."), m.Next("sema-app init my-app", "then sema-app deploy")), true
	}
	table := term.Table{Headers: []string{"APP", "STATUS", "REVISION", "WORKERS", "SESSIONS"}}
	for _, a := range page.Apps {
		word, tone, live := appPhase(a)
		workers := fmt.Sprint(a.ReadyReplicas)
		if a.Spec != nil && a.Spec.MaxReplicas > 0 {
			workers += fmt.Sprintf(" / %d", a.Spec.MaxReplicas)
		}
		if a.StartingReplicas > 0 {
			workers += m.Text(fmt.Sprintf(" · %d starting", a.StartingReplicas))
		}
		table.Rows = append(table.Rows, []term.Cell{
			term.TextCell(a.App), {Text: m.State(term.ToneNone, word, live), Tone: tone}, term.TextCell(revisionLabel(m, a)),
			term.TextCell(workers), term.TextCell(fmt.Sprint(a.OpenSessions)),
		})
	}
	lines = append(lines, m.RenderTable(table)...)
	if page.NextAfter != "" {
		lines = append(lines, "", m.Next("sema-app app list --after "+page.NextAfter, "more apps"))
	}
	return lines, true
}

func appStatusScreen(m term.Mode, data json.RawMessage, now time.Time) ([]string, bool) {
	var app appdir.OrgApp
	if !decode(data, &app) || app.App == "" {
		return nil, false
	}
	word, tone, live := appPhase(app.OrgAppStatus)
	lines := []string{m.Header(app.App, "") + "  " + m.State(tone, word, live), ""}
	lines = append(lines, m.RenderCard(statusFields(m, app))...)
	if app.Runtime != nil && len(app.Runtime.Replicas) > 0 {
		lines = append(lines, "")
		lines = append(lines, m.RenderTable(replicaTable(m, app.Runtime.Replicas, now))...)
		if app.Runtime.ReplicasTruncated {
			lines = append(lines, "  "+m.Paint(term.ToneDim, "more workers not shown · --output json lists them all"))
		}
	}
	if timeline := startTimelineLines(m, app.Runtime); timeline != nil {
		lines = append(append(lines, ""), timeline...)
	}
	if app.Runtime != nil && len(app.Runtime.RecentFailures) > 0 {
		f := app.Runtime.RecentFailures[0]
		lines = append(lines, "", "  "+m.Glyph(term.GlyphWarn)+" "+m.Paint(term.ToneText, m.Text(fmt.Sprintf("%s failed %s: %s", short(f.Replica, 12), ago(f.At, now), f.Reason))))
		lines = append(lines, m.Next("sema-app app diagnostics --name "+app.App, plural(len(app.Runtime.RecentFailures), "recent failure")))
		return lines, true
	}
	return append(lines, "", m.Next("sema-app app logs --follow --name "+app.App, "")), true
}

func statusFields(m term.Mode, app appdir.OrgApp) []term.Field {
	text := func(s string) string { return m.Paint(term.ToneText, s) }
	dim := func(s string) string { return m.Paint(term.ToneDim, s) }
	workers := text(fmt.Sprintf("%d ready", app.ReadyReplicas))
	if app.StartingReplicas > 0 {
		workers += dim(" · ") + m.Paint(term.ToneAmber, fmt.Sprintf("%d starting", app.StartingReplicas))
	}
	if s := app.Spec; s != nil && s.MaxReplicas > 0 {
		workers += dim(fmt.Sprintf(" · min warm %d · max %d", s.MinWarm, s.MaxReplicas))
	}
	fields := []term.Field{{Label: "Workers", Value: workers}}
	if app.Runtime != nil {
		held, capacity := 0, 0
		for _, r := range app.Runtime.Replicas {
			held += r.HeldSlots
			capacity += r.CapacitySlots
		}
		if capacity > 0 {
			fields = append(fields, term.Field{Label: "Slots", Value: m.Meter(held, capacity, 12) + "  " +
				text(fmt.Sprintf("%d of %d free", app.AvailableSlots, capacity)) + dim(fmt.Sprintf(" · %d in use", held))})
		}
	}
	fields = append(fields, term.Field{Label: "Sessions", Value: text(fmt.Sprintf("%d open", app.OpenSessions))})
	if s := app.Spec; s != nil {
		hw := "CPU"
		if s.GPU.Type != "" {
			hw = fmt.Sprintf("%s × %d", s.GPU.Type, max(s.GPU.Count, 1))
		}
		fields = append(fields,
			term.Field{Label: "Hardware", Value: text(hw)},
			term.Field{Label: "Recycle", Value: text(s.Recycle) + dim(fmt.Sprintf(" · %d sessions per worker · %s", s.SessionsPerReplica, strings.ReplaceAll(s.Protocol, "_", " ")))})
	}
	rollout := "active " + short(app.ActiveRevision, 12)
	switch {
	case app.ActiveRevision == "":
		rollout = "no active revision"
	case app.DesiredRevision == app.ActiveRevision:
		rollout += dim(" = desired")
	case app.DesiredRevision != "":
		rollout += " → desired " + m.Paint(term.ToneAmber, short(app.DesiredRevision, 12))
	}
	fields = append(fields, term.Field{Label: "Rollout", Value: text(rollout)})
	if app.ResolvedImage != nil && app.ResolvedImage.Reference != "" {
		fields = append(fields, term.Field{Label: "Image", Value: text(shortImage(m, app.ResolvedImage.Reference))})
	}
	if app.SessionPath != "" {
		fields = append(fields, term.Field{Label: "Endpoint", Value: text(app.SessionPath)})
	}
	if app.Runtime != nil {
		for _, line := range machineProgress(app) {
			fields = append(fields, term.Field{Label: "Starting", Value: m.Paint(term.ToneAmber, line)})
		}
	}
	if app.Runtime != nil {
		for _, r := range app.Runtime.Revisions {
			if f := r.StartFailed; f != nil {
				fields = append(fields, term.Field{Label: "Failed", Value: m.Paint(term.ToneError, f.Message) +
					dim(" · revision "+short(r.RevisionID, 12)+" · no new workers start · since "+f.FailedAt.Local().Format("15:04"))})
			}
		}
	}
	if app.Runtime != nil && app.Runtime.PlacementBlocked != nil {
		b := app.Runtime.PlacementBlocked
		fields = append(fields, term.Field{Label: "Blocked", Value: m.Paint(term.ToneError, b.Reason) + dim(" · since "+b.Since.Local().Format("15:04"))})
	}
	return fields
}

func replicaTable(m term.Mode, replicas []appdir.AppReplicaRuntime, now time.Time) term.Table {
	table := term.Table{Headers: []string{"WORKER", "PHASE", "SESSIONS", "UP", "REVISION"}}
	for _, r := range replicas {
		phase, tone := r.Phase, term.ToneText
		switch r.Phase {
		case "ready":
			tone = term.ToneGreen
		case "starting":
			tone = term.ToneAmber
			if r.StartupPhase != "" {
				phase = "starting · " + strings.ReplaceAll(r.StartupPhase, "_", " ")
			}
		case "failed", "lost":
			tone = term.ToneRed
		case "draining", "recycling", "retiring":
			tone = term.ToneAmber
		}
		up := "–"
		if r.LaunchedAt != nil {
			up = uptime(*r.LaunchedAt, now)
		}
		table.Rows = append(table.Rows, []term.Cell{
			term.TextCell(short(r.ReplicaID, 12)), {Text: phase, Tone: tone},
			term.TextCell(fmt.Sprintf("%d/%d", r.HeldSlots, r.CapacitySlots)), term.TextCell(up), term.TextCell(short(r.RevisionID, 12)),
		})
	}
	return table
}

// trafficScreen leads the app's status with what the action did.
func trafficScreen(done, meaning string) screen {
	return func(m term.Mode, data json.RawMessage, now time.Time) ([]string, bool) {
		lines, ok := appStatusScreen(m, data, now)
		if !ok {
			return nil, false
		}
		var app appdir.OrgApp
		_ = decode(data, &app)
		head := m.Glyph(term.GlyphDone) + " " + m.Paint(term.ToneText, done+" ") + m.Bold(app.App) + "  " + m.Paint(term.ToneDim, meaning)
		return append([]string{head, ""}, lines...), true
	}
}

func drainScreen(m term.Mode, data json.RawMessage, now time.Time) ([]string, bool) {
	var r appdir.WorkerRelease
	if !decode(data, &r) || r.Allocation == "" {
		return nil, false
	}
	return []string{
		m.Glyph(term.GlyphDone) + " " + m.Paint(term.ToneText, "Draining ") + m.Bold(short(r.Allocation, 14)) + "  " + m.Paint(term.ToneDim, m.Text("requested "+ago(r.RequestedAt, now))),
		"  " + m.Paint(term.ToneMuted, "It takes no new sessions; it stops once its open sessions end."),
		m.Next("sema-app app status", "watch it leave"),
	}, true
}

func replaceScreen(m term.Mode, data json.RawMessage, now time.Time) ([]string, bool) {
	var r appdir.WorkerReplacement
	if !decode(data, &r) || r.ID == "" {
		return nil, false
	}
	glyph, word := term.GlyphActive, "Replacing"
	if r.State == "done" {
		glyph, word = term.GlyphDone, "Replaced"
	}
	if r.State == "cancelled" {
		glyph, word = term.GlyphWarn, "Replacement cancelled for"
	}
	return []string{
		m.Glyph(glyph) + " " + m.Paint(term.ToneText, word+" ") + m.Bold(short(r.Worker, 14)) + "  " + m.Paint(term.ToneDim, m.Text(r.App+" · "+r.ID+" · "+ago(r.RequestedAt, now))),
		"  " + m.Paint(term.ToneMuted, "A new worker of the same revision starts; this one drains once it is up."),
		m.Next("sema-app app status --name "+r.App, "watch the swap"),
	}, true
}

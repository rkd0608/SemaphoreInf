package main

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/semaphoreinf/platform/cmd/sema-app/term"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

func init() {
	registerScreens(map[string]screen{
		"deployment list":     deploymentListScreen,
		"deployment status":   deploymentScreen,
		"deployment stage":    deploymentScreen,
		"deployment promote":  deploymentScreen,
		"deployment cancel":   deploymentScreen,
		"deployment rollback": deploymentScreen,
		"deployment revision": revisionScreen,
	})
}

// deploymentState is how an operation's state reads, and its tone.
func deploymentState(d appdir.OrgDeployment) (string, term.Tone, bool) {
	if d.StartFailed != nil && d.State != "cancelled" && d.State != "superseded" {
		return d.State + " · start failed", term.ToneRed, false
	}
	switch d.State {
	case "staged":
		if d.StartupFailure != nil {
			return "staged · start failed", term.ToneRed, false
		}
		if d.CandidateReady {
			return "staged · ready", term.ToneAmber, true
		}
		return "staged", term.ToneAmber, true
	case "promoted":
		return "promoted", term.ToneGreen, true
	case "failed":
		return "failed", term.ToneRed, false
	}
	return d.State, term.ToneDim, false
}

func deploymentListScreen(m term.Mode, data json.RawMessage, now time.Time) ([]string, bool) {
	var ops []appdir.OrgDeployment
	if !decode(data, &ops) || ops == nil {
		return nil, false
	}
	if len(ops) == 0 {
		return []string{m.Header("Deployments", ""), "", "  " + m.Paint(term.ToneMuted, "No deployments yet."), m.Next("sema-app deploy", "")}, true
	}
	lines := []string{m.Header("Deployments", ops[0].App+" · "+plural(len(ops), "operation")), ""}
	table := term.Table{Headers: []string{"OPERATION", "STATE", "REVISION", "IMAGE", "CREATED"}}
	for _, d := range ops {
		word, tone, live := deploymentState(d)
		revision := short(d.RevisionID, 12)
		if d.RollbackSource != "" {
			revision += m.Text(" ← rollback")
		}
		image := "–"
		if d.Image != "" {
			image = shortImage(m, d.Image)
		}
		table.Rows = append(table.Rows, []term.Cell{
			term.TextCell(short(d.ID, 14)), {Text: m.State(term.ToneNone, word, live), Tone: tone},
			term.TextCell(revision), term.TextCell(image), {Text: ago(d.CreatedAt, now), Tone: term.ToneMuted},
		})
	}
	lines = append(lines, m.RenderTable(table)...)
	return append(lines, "", m.Next(deploymentNext(ops[0]))), true
}

// deploymentNext is the command that moves an operation on, or the status to check.
func deploymentNext(d appdir.OrgDeployment) (string, string) {
	app := " --app " + d.App
	switch {
	case d.StartFailed != nil && d.State == "staged":
		return "sema-app deployment stage" + app + " --spec app.json --idempotency-key KEY", "stage a fixed release; this revision starts nothing more"
	case d.StartFailed != nil:
		return "sema-app deploy", "deploy again to retry, or stage a fixed release"
	case d.State == "staged" && d.StartupFailure != nil:
		return "sema-app app diagnostics --name " + d.App, "why the candidate failed to start"
	case d.State == "staged" && d.CandidateReady:
		return "sema-app deployment promote" + app + " --operation " + d.ID, "make it live"
	case d.State == "staged":
		return "sema-app deployment status" + app + " --operation " + d.ID, "candidate still starting"
	case d.State == "promoted":
		return "sema-app app status --name " + d.App, ""
	}
	return "sema-app deployment list" + app, ""
}

func deploymentScreen(m term.Mode, data json.RawMessage, now time.Time) ([]string, bool) {
	var d appdir.OrgDeployment
	if !decode(data, &d) || d.ID == "" {
		return nil, false
	}
	word, tone, live := deploymentState(d)
	text := func(s string) string { return m.Paint(term.ToneText, s) }
	fields := []term.Field{
		{Label: "Operation", Value: text(d.ID)},
		{Label: "Revision", Value: text(d.RevisionID)},
	}
	if d.RollbackSource != "" {
		fields = append(fields, term.Field{Label: "Rollback", Value: text("from " + d.RollbackSource)})
	}
	if d.Image != "" {
		fields = append(fields, term.Field{Label: "Image", Value: text(shortImage(m, d.Image))})
	}
	fields = append(fields, term.Field{Label: "Created", Value: text(ago(d.CreatedAt, now))},
		term.Field{Label: "Updated", Value: text(ago(d.UpdatedAt, now))})
	lines := []string{m.Header("Deployment", d.App) + "  " + m.State(tone, word, live), ""}
	lines = append(lines, m.RenderCard(fields)...)
	if f := d.StartFailed; f != nil {
		lines = append(lines, "", m.RenderFailure(startFailedView(f, d.App, now)))
	} else if f := d.StartupFailure; f != nil {
		lines = append(lines, "", m.RenderFailure(term.Failure{
			What: "Candidate failed during " + strings.ReplaceAll(string(f.Phase), "_", " "),
			Why:  f.Reason + " · " + short(f.ReplicaID, 12) + " · " + ago(f.FailedAt, now),
		}))
	}
	return append(lines, "", m.Next(deploymentNext(d))), true
}

func revisionScreen(m term.Mode, data json.RawMessage, now time.Time) ([]string, bool) {
	var r appdir.OrgRevision
	if !decode(data, &r) || r.ID == "" {
		return nil, false
	}
	text := func(s string) string { return m.Paint(term.ToneText, s) }
	fields := []term.Field{{Label: "Revision", Value: text(r.ID)}, {Label: "Created", Value: text(ago(r.CreatedAt, now))}}
	if r.ResolvedImage != nil && r.ResolvedImage.Reference != "" {
		fields = append(fields, term.Field{Label: "Image", Value: text(shortImage(m, r.ResolvedImage.Reference))})
		if r.ResolvedImage.Platform != "" {
			fields = append(fields, term.Field{Label: "Platform", Value: text(r.ResolvedImage.Platform)})
		}
	}
	fields = append(fields, term.Field{Label: "Spec", Value: text(m.Text(short(r.SpecSHA256, 12) + "…"))})
	if r.Artifacts != nil {
		var total int64
		for _, file := range r.Artifacts.Files {
			total += file.Size
		}
		fields = append(fields, term.Field{Label: "Weights", Value: text(m.Text(plural(len(r.Artifacts.Files), "file") + " · " + byteSize(total) + " at " + r.Artifacts.MountPath))})
	}
	if n := len(r.SecretVersions); n > 0 {
		fields = append(fields, term.Field{Label: "Secrets", Value: text(plural(n, "pinned version"))})
	}
	lines := []string{m.Header("Revision", r.App), ""}
	lines = append(lines, m.RenderCard(fields)...)
	if f := r.StartFailed; f != nil {
		lines = append(lines, "", m.RenderFailure(startFailedView(f, r.App, now)))
	} else if f := r.StartupFailure; f != nil {
		lines = append(lines, "", m.RenderFailure(term.Failure{
			What: "Failed during " + strings.ReplaceAll(string(f.Phase), "_", " "),
			Why:  f.Reason + " · " + ago(f.FailedAt, now),
		}))
	}
	return append(lines, "", m.Next("sema-app deployment rollback --revision "+r.ID+" --idempotency-key KEY", "make it live again")), true
}

// startFailedView explains a revision the crash-loop guard stopped (ADR-144).
func startFailedView(f *appdir.RevisionStartFailure, app string, now time.Time) term.Failure {
	return term.Failure{
		What: strings.ToUpper(f.Message[:1]) + f.Message[1:],
		Why: "each time in " + strings.ReplaceAll(f.Phase, "_", " ") + " (" + f.Reason + "), last " + ago(f.FailedAt, now) +
			"; no new workers start for this revision",
		Fix: "sema-app app diagnostics --name " + app,
	}
}

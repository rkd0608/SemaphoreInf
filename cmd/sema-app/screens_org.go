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
		"org list":           orgListScreen,
		"org create":         orgCreatedScreen,
		"org rename":         orgCreatedScreen,
		"org members":        membersScreen,
		"org audit":          auditScreen,
		"org archive":        archiveScreen,
		"org archive-status": archiveScreen,
		"org-key list":       keyListScreen,
		"org-key create":     keyCreatedScreen,
		"org-secret create":  secretCreatedScreen,
		"invite create":      inviteCreatedScreen,
		"invite redeem":      inviteRedeemedScreen,
	})
}

func roleTone(role string) term.Tone {
	switch role {
	case "owner":
		return term.ToneAmber
	case "admin":
		return term.ToneBlue
	case "developer":
		return term.ToneGreen
	}
	return term.ToneMuted
}

func orgListScreen(m term.Mode, data json.RawMessage, _ time.Time) ([]string, bool) {
	var orgs []appdir.Organization
	if !decode(data, &orgs) || orgs == nil {
		return nil, false
	}
	lines := []string{m.Header("Organizations", plural(len(orgs), "organization")), ""}
	if len(orgs) == 0 {
		return append(lines, "  "+m.Paint(term.ToneMuted, "You are not in an organization yet."), m.Next("sema-app org create --name NAME", "")), true
	}
	table := term.Table{Headers: []string{"NAME", "ID", "ROLE", "STATE"}}
	for _, o := range orgs {
		tone := term.ToneGreen
		if o.State != "active" {
			tone = term.ToneDim
		}
		table.Rows = append(table.Rows, []term.Cell{term.TextCell(o.Name), {Text: o.ID, Tone: term.ToneMuted},
			{Text: o.Role, Tone: roleTone(o.Role)}, {Text: o.State, Tone: tone}})
	}
	lines = append(lines, m.RenderTable(table)...)
	return append(lines, "", m.Next("sema-app org use ORG_ID", "make one your default")), true
}

func orgCreatedScreen(m term.Mode, data json.RawMessage, _ time.Time) ([]string, bool) {
	var o appdir.Organization
	if !decode(data, &o) || o.ID == "" {
		return nil, false
	}
	return []string{
		m.Glyph(term.GlyphDone) + " " + m.Paint(term.ToneText, "Organization ") + m.Bold(o.Name) + "  " + m.Paint(term.ToneDim, m.Text(o.ID+" · you are "+o.Role)),
		m.Next("sema-app invite create --email EMAIL", "add a teammate"),
	}, true
}

func membersScreen(m term.Mode, data json.RawMessage, _ time.Time) ([]string, bool) {
	var members []appdir.OrgMember
	if !decode(data, &members) || members == nil {
		return nil, false
	}
	lines := []string{m.Header("Members", plural(len(members), "member")), ""}
	table := term.Table{Headers: []string{"MEMBER", "ROLE", "SUBJECT"}}
	for _, p := range members {
		table.Rows = append(table.Rows, []term.Cell{term.TextCell(p.Email), {Text: p.Role, Tone: roleTone(p.Role)}, {Text: p.Subject, Tone: term.ToneDim}})
	}
	lines = append(lines, m.RenderTable(table)...)
	return append(lines, "", m.Next("sema-app org member-role --subject SUBJECT --role ROLE", "")), true
}

// auditTone colours an action by its verb: red for removals, amber for changes to what
// serves, blue for everything else.
func auditTone(action string) term.Tone {
	switch {
	case strings.Contains(action, "revoke"), strings.Contains(action, "delete"), strings.Contains(action, "remove"),
		strings.Contains(action, "archive"), strings.Contains(action, "disable"):
		return term.ToneRed
	case strings.HasPrefix(action, "app."), strings.HasPrefix(action, "deployment."), strings.HasPrefix(action, "revision."):
		return term.ToneAmber
	}
	return term.ToneBlue
}

func auditScreen(m term.Mode, data json.RawMessage, now time.Time) ([]string, bool) {
	var events []appdir.OrgAuditEvent
	if !decode(data, &events) || events == nil {
		return nil, false
	}
	lines := []string{m.Header("Audit", "newest first · "+plural(len(events), "event")), ""}
	if len(events) == 0 {
		return append(lines, "  "+m.Paint(term.ToneMuted, "No events yet.")), true
	}
	table := term.Table{Headers: []string{"WHEN", "WHO", "ACTION", "TARGET"}}
	for _, e := range events {
		who := e.ActorLabel
		switch {
		case who == "":
			who = e.ActorID
		case e.ActorKind == "service_key":
			who += " (key)"
		}
		when := e.CreatedAt.Local().Format("15:04")
		if now.Sub(e.CreatedAt) >= 24*time.Hour {
			when = e.CreatedAt.Local().Format("Jan 2")
		}
		action := e.Action
		if e.Result != "" && e.Result != "succeeded" {
			action += " · " + e.Result
		}
		table.Rows = append(table.Rows, []term.Cell{{Text: when, Tone: term.ToneDim}, term.TextCell(who), {Text: action, Tone: auditTone(e.Action)}, {Text: e.Target, Tone: term.ToneMuted}})
	}
	return append(lines, m.RenderTable(table)...), true
}

func archiveScreen(m term.Mode, data json.RawMessage, now time.Time) ([]string, bool) {
	var a appdir.OrgArchive
	if !decode(data, &a) || a.OrgID == "" || a.Phase == "" {
		return nil, false
	}
	lines := []string{m.Header("Archive", a.OrgID), ""}
	if a.ArchivedAt != nil {
		return append(lines, m.Render(term.Step{Glyph: term.GlyphDone, Label: "Archived", Detail: ago(*a.ArchivedAt, now)})), true
	}
	detail := func(n int, what string) string { return plural(n, what) + " left" }
	glyph := func(n int) term.Glyph {
		if n == 0 {
			return term.GlyphDone
		}
		return term.GlyphActive
	}
	lines = append(lines,
		m.Render(term.Step{Glyph: glyph(a.OpenSessions), Label: "Sessions", Detail: detail(a.OpenSessions, "open session")}),
		m.Render(term.Step{Glyph: glyph(a.UnreleasedReplicas), Label: "Workers", Detail: detail(a.UnreleasedReplicas, "worker")}),
		m.Render(term.Step{Glyph: glyph(a.OpenAllocations), Label: "Allocations", Detail: detail(a.OpenAllocations, "allocation")}),
	)
	return append(lines, "", m.Next("sema-app org archive-status", "check again; archiving finishes on its own")), true
}

func keyListScreen(m term.Mode, data json.RawMessage, now time.Time) ([]string, bool) {
	var keys []appdir.OrgServiceKey
	if !decode(data, &keys) || keys == nil {
		return nil, false
	}
	lines := []string{m.Header("Service keys", plural(len(keys), "key")), ""}
	if len(keys) == 0 {
		return append(lines, "  "+m.Paint(term.ToneMuted, "No service keys."), m.Next("sema-app org-key create --name NAME --scopes SCOPES", "")), true
	}
	table := term.Table{Headers: []string{"NAME", "ID", "SCOPES", "EXPIRES", "LAST USED"}}
	for _, k := range keys {
		expires, tone := until(k.ExpiresAt, now), term.ToneText
		switch {
		case k.RevokedAt != nil:
			expires, tone = "revoked", term.ToneDim
		case k.ExpiresAt.Before(now):
			tone = term.ToneDim
		case k.ExpiresAt.Sub(now) < 24*time.Hour:
			tone = term.ToneAmber // about to break whatever uses it
		}
		used := "never"
		if k.LastUsedAt != nil {
			used = ago(*k.LastUsedAt, now)
		}
		name := k.Name
		if k.App != "" {
			name += " · " + k.App
		}
		table.Rows = append(table.Rows, []term.Cell{term.TextCell(name), {Text: k.ID, Tone: term.ToneMuted}, term.TextCell(strings.Join(k.Scopes, " ")),
			{Text: expires, Tone: tone}, {Text: used, Tone: term.ToneMuted}})
	}
	lines = append(lines, m.RenderTable(table)...)
	return append(lines, "", m.Next("sema-app org-key revoke --key ID", "")), true
}

func keyCreatedScreen(m term.Mode, data json.RawMessage, now time.Time) ([]string, bool) {
	var k appdir.OrgServiceKey
	if !decode(data, &k) || k.ID == "" || k.Token == "" {
		return nil, false
	}
	lines := []string{m.Header("Service key", k.Name), "", "  " + m.Bold(m.Paint(term.ToneAmber, k.Token)), "",
		"  " + m.Glyph(term.GlyphWarn) + " " + m.Bold(m.Paint(term.ToneText, "Copy it now.")) + " " + m.Paint(term.ToneMuted, "It is not shown again."), ""}
	fields := []term.Field{
		{Label: "Scopes", Value: m.Paint(term.ToneText, strings.Join(k.Scopes, " · "))},
		{Label: "Expires", Value: m.Paint(term.ToneText, until(k.ExpiresAt, now)) + m.Paint(term.ToneDim, "  --ttl-seconds to change")},
		{Label: "ID", Value: m.Paint(term.ToneText, k.ID)},
	}
	if k.App != "" {
		fields = append(fields, term.Field{Label: "App", Value: m.Paint(term.ToneText, k.App)})
	}
	return append(lines, m.RenderCard(fields)...), true
}

func secretCreatedScreen(m term.Mode, data json.RawMessage, now time.Time) ([]string, bool) {
	var v appdir.OrgSecretVersion
	if !decode(data, &v) || v.ID == "" {
		return nil, false
	}
	return []string{
		m.Glyph(term.GlyphDone) + " " + m.Paint(term.ToneText, "Stored ") + m.Bold(v.Name) + m.Paint(term.ToneText, " for "+v.App) + "  " + m.Paint(term.ToneDim, m.Text("version "+v.ID+" · "+ago(v.CreatedAt, now))),
		"  " + m.Paint(term.ToneMuted, "A revision uses it only once staged with it pinned:"),
		m.Next("sema-app deployment stage --secret-versions "+v.ID+" …", ""),
	}, true
}

func inviteCreatedScreen(m term.Mode, data json.RawMessage, now time.Time) ([]string, bool) {
	var inv appdir.OrgInvite
	if !decode(data, &inv) || inv.Token == "" {
		return nil, false
	}
	return []string{
		m.Glyph(term.GlyphDone) + " " + m.Paint(term.ToneText, "Invitation created") + "  " + m.Paint(term.ToneDim, m.Text(inv.ID+" · expires "+until(inv.ExpiresAt, now))),
		"",
		"  " + m.Paint(term.ToneDim, "Send them this token; it is not shown again:"),
		"  " + m.Bold(m.Paint(term.ToneAmber, inv.Token)),
		"",
		"  " + m.Paint(term.ToneDim, "They run, after signing in:"),
		m.Next("SEMA_INVITE_TOKEN=<token> sema-app invite redeem --org ORG_ID", ""),
	}, true
}

func inviteRedeemedScreen(m term.Mode, data json.RawMessage, _ time.Time) ([]string, bool) {
	var p appdir.OrgMember
	if !decode(data, &p) || p.Role == "" {
		return nil, false
	}
	return []string{m.Glyph(term.GlyphDone) + " " + m.Paint(term.ToneText, "Joined as ") + m.Paint(roleTone(p.Role), p.Role) + "  " + m.Paint(term.ToneDim, p.Email)}, true
}

package main

import (
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"

	"github.com/semaphoreinf/platform/cmd/sema-app/term"
)

// hostOf is an origin without its scheme, the way people say it: api.semafore.app.
func hostOf(origin string) string {
	if u, err := url.Parse(origin); err == nil && u.Host != "" {
		return u.Host
	}
	return origin
}

// printLoginPrompt shows the sign-in code large enough to compare with the browser.
func printLoginPrompt(m term.Mode, w io.Writer, page, code string, opened bool) {
	spaced := strings.Join(strings.Split(strings.ReplaceAll(code, "-", " - "), ""), " ")
	spaced = strings.ReplaceAll(spaced, "   -   ", m.Text("  ·  "))
	lines := []string{
		m.Header("Sign in to Semafore", hostOf(page)), "",
		"  " + m.Paint(term.ToneDim, "Your code") + "   " + m.Bold(m.Paint(term.ToneAmber, spaced)), "",
	}
	if opened {
		lines = append(lines, "  "+m.Glyph(term.GlyphNext)+" "+m.Paint(term.ToneText, "Opened ")+m.Paint(term.ToneBlue, hostOf(page))+m.Paint(term.ToneText, " in your browser."),
			"    "+m.Paint(term.ToneMuted, "Check the code matches, then approve."))
	} else {
		lines = append(lines, "  "+m.Glyph(term.GlyphNext)+" "+m.Paint(term.ToneText, "Open ")+m.Paint(term.ToneBlue, page),
			"    "+m.Paint(term.ToneMuted, "on any device where you can sign in, and check the code matches."))
	}
	_, _ = fmt.Fprintln(w, strings.Join(lines, "\n")+"\n")
}

// whoamiCard is the signed-in identity at a terminal.
func whoamiCard(m term.Mode, origin, email, subject, org string) string {
	fields := []term.Field{
		{Label: "Origin", Value: m.Paint(term.ToneText, hostOf(origin))},
		{Label: "Subject", Value: m.Paint(term.ToneMuted, subject)},
	}
	next := m.Next("sema-app org use", "pick a default organization")
	if org != "" {
		fields = append(fields, term.Field{Label: "Org", Value: m.Paint(term.ToneText, org) + m.Paint(term.ToneDim, "  default for commands")})
		next = m.Next("sema-app org use", "switch organization")
	}
	lines := append([]string{m.Header(email, ""), ""}, m.RenderCard(fields)...)
	return strings.Join(append(lines, "", next), "\n")
}

// sessionsScreen lists the person's sign-in sessions, this CLI's marked.
func sessionsScreen(m term.Mode, origin string, sessions []hostedSessionRow, now time.Time) []string {
	lines := []string{m.Header("Your sessions", hostOf(origin)+m.Text(" · ")+plural(len(sessions), "session")), ""}
	table := term.Table{Headers: []string{"", "ID", "DEVICE", "KIND", "LAST USED", "EXPIRES"}}
	for _, s := range sessions {
		mark, last, device := term.Cell{Text: " "}, "never", s.Label
		if s.Current {
			mark = term.Cell{Text: m.Text("●"), Tone: term.ToneAmber}
		}
		if s.LastUsedAt != nil {
			last = ago(*s.LastUsedAt, now)
		}
		if device == "" {
			device = "–"
		}
		table.Rows = append(table.Rows, []term.Cell{mark, {Text: s.ID, Tone: term.ToneMuted}, term.TextCell(device), term.TextCell(s.Kind),
			{Text: last, Tone: term.ToneMuted}, {Text: until(s.ExpiresAt, now), Tone: term.ToneMuted}})
	}
	lines = append(lines, m.RenderTable(table)...)
	return append(lines, "", "  "+m.Paint(term.ToneDim, m.Text("● this CLI")), m.Next("sema-app auth sessions revoke ID", "end one; --others ends all but this"))
}

var doctorLabels = map[string]string{"binary": "sema-app", "docker": "Docker", "port": "Port", "gpu": "GPU", "hosted-api": "Hosted API", "identity": "Identity"}

// doctorScreen shows each check with its own detail; a detail's advice after the first
// sentence goes on the line below, so the finding reads first.
func doctorScreen(m term.Mode, checks []doctorCheck) []string {
	lines := []string{m.Header("doctor", "this machine and the hosted API"), ""}
	counts := map[string]int{}
	for _, c := range checks {
		counts[c.Status]++
		glyph, tone := term.GlyphDone, term.ToneMuted
		switch c.Status {
		case "fail":
			glyph, tone = term.GlyphFail, term.ToneText
		case "warn":
			glyph = term.GlyphWarn
		case "skip":
			glyph, tone = term.GlyphSkip, term.ToneDim
		}
		label := doctorLabels[c.Name]
		if label == "" {
			label = c.Name
		}
		finding, advice, found := strings.Cut(c.Detail, ". ")
		if !found {
			finding, advice, _ = strings.Cut(c.Detail, "; ")
		}
		lines = append(lines, "  "+m.Glyph(glyph)+" "+m.Paint(term.ToneText, fmt.Sprintf("%-12s", label))+" "+m.Paint(tone, m.Fit(m.Text(finding), term.Width-18)))
		if advice != "" {
			lines = append(lines, "                 "+m.Paint(term.ToneDim, m.Fit(m.Text(advice), term.Width-18)))
		}
	}
	summary := []string{}
	for _, s := range []struct{ status, word string }{{"pass", "passed"}, {"warn", "warned"}, {"fail", "failed"}, {"skip", "skipped"}} {
		if counts[s.status] > 0 {
			summary = append(summary, fmt.Sprintf("%d %s", counts[s.status], s.word))
		}
	}
	return append(lines, "", "  "+m.Paint(term.ToneDim, m.Text(strings.Join(summary, " · "))))
}

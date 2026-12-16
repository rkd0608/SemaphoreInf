package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/semaphoreinf/platform/cmd/sema-app/term"
)

// A screen draws an API reply's data for a person at a terminal. It returns false when the
// data is not what it expects, and the caller then prints the JSON as before: a screen never
// fills a gap with a guess. Screens run only when stdout is a terminal and --output json is
// not set, so piped and scripted output is unchanged.
type screen func(m term.Mode, data json.RawMessage, now time.Time) ([]string, bool)

// screens is keyed by command and verb, as the dispatchers name them.
var screens = map[string]screen{}

func registerScreens(s map[string]screen) {
	for name, fn := range s {
		screens[name] = fn
	}
}

// renderScreen decodes an API envelope and draws its data with the named screen.
func renderScreen(name string, m term.Mode, reply []byte, now time.Time) (string, bool) {
	draw, found := screens[name]
	if !found || !m.Interactive {
		return "", false
	}
	var envelope struct {
		OK   bool            `json:"ok"`
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal(reply, &envelope) != nil || !envelope.OK || len(envelope.Data) == 0 {
		return "", false
	}
	lines, ok := draw(m, envelope.Data, now)
	if !ok || len(lines) == 0 {
		return "", false
	}
	return strings.Join(lines, "\n") + "\n", true
}

// printReply shows a successful reply: its screen at a terminal, otherwise the JSON.
func printReply(out io.Writer, name string, reply []byte) error {
	if name != "" {
		if text, ok := renderScreen(name, writerMode(out), reply, time.Now()); ok {
			_, err := io.WriteString(out, text)
			return err
		}
	}
	return printCLIResultTo(out, reply)
}

// decode reads data into v, reporting whether it fit.
func decode(data json.RawMessage, v any) bool { return json.Unmarshal(data, v) == nil }

// ago says how long before now t was, the way a person would: "just now", "4 min ago",
// "3 hours ago", "yesterday", then the date.
func ago(t, now time.Time) string {
	d := now.Sub(t)
	switch {
	case t.IsZero():
		return ""
	case d < 0:
		return until(t, now)
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return plural(int(d.Hours()), "hour") + " ago"
	case d < 48*time.Hour:
		return "yesterday"
	case t.Year() == now.Year():
		return t.Local().Format("Jan 2")
	default:
		return t.Local().Format("Jan 2 2006")
	}
}

// until says how long after now t is: "in 23 hours", "expired".
func until(t, now time.Time) string {
	d := t.Sub(now)
	switch {
	case d <= 0:
		return "expired"
	case d < time.Minute:
		return fmt.Sprintf("in %ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("in %d min", int(d.Minutes()))
	case d < 48*time.Hour:
		return "in " + plural(int(d.Hours()), "hour")
	default:
		return "in " + plural(int(d.Hours()/24), "day")
	}
}

// uptime is a running time in hours and minutes: "41m", "3h 12m", "2d 4h".
func uptime(since, now time.Time) string {
	d := now.Sub(since)
	switch {
	case since.IsZero() || d < 0:
		return ""
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh %dm", int(d.Hours()), int(d.Minutes())%60)
	default:
		return fmt.Sprintf("%dd %dh", int(d.Hours()/24), int(d.Hours())%24)
	}
}

func plural(n int, unit string) string {
	if n == 1 {
		return "1 " + unit
	}
	return fmt.Sprintf("%d %ss", n, unit)
}

// short cuts an opaque ID to a length a person can read and still match by prefix.
func short(id string, n int) string {
	if len(id) <= n {
		return id
	}
	return id[:n]
}

// shortImage shows an image reference as its digest prefix: sha256:77ae1c2b….
func shortImage(m term.Mode, ref string) string {
	if at := strings.LastIndex(ref, "@"); at >= 0 {
		ref = ref[at+1:]
	}
	if len(ref) > len("sha256:")+12 {
		return m.Text(ref[:len("sha256:")+12] + "…")
	}
	return ref
}

func minutes(v float64) string {
	if v < 10 {
		return fmt.Sprintf("%.1f min", v)
	}
	return fmt.Sprintf("%s min", thousands(int(v+0.5)))
}

func thousands(n int) string {
	s := fmt.Sprint(n)
	if n < 0 {
		return "-" + thousands(-n)
	}
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

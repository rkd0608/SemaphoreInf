package term

import (
	"fmt"
	"io"
	"strings"
	"time"
)

// Width is the column budget every line is laid out for.
const Width = 80

// labelColumn is where a step's detail starts, so details line up down the screen.
const labelColumn = 26

// Step is one line of progress: a marker, what happened, a measured detail and how long it took.
type Step struct {
	Glyph   Glyph
	Label   string
	Detail  string
	Elapsed time.Duration // zero hides the time
}

// Render lays the step out in one line of at most Width columns, time right-aligned.
func (m Mode) Render(s Step) string {
	elapsed := ""
	if s.Elapsed > 0 {
		elapsed = Duration(s.Elapsed)
	}
	// The label leaves at least one space before the detail column.
	label := m.Fit(m.Text(s.Label), labelColumn-5)
	head := "  " + m.Glyph(s.Glyph) + " " + m.Paint(ToneText, label)
	pad := labelColumn - Visible(head)
	if pad < 1 {
		pad = 1
	}
	room := Width - labelColumn - len(elapsed) - 1
	detail := m.Fit(m.Text(s.Detail), room)
	line := head + strings.Repeat(" ", pad) + m.Paint(ToneMuted, detail)
	if elapsed == "" {
		return strings.TrimRight(line, " ")
	}
	gap := Width - Visible(line) - len(elapsed)
	if gap < 1 {
		gap = 1
	}
	return line + strings.Repeat(" ", gap) + m.Paint(ToneDim, elapsed)
}

// Duration formats a measured time the way every screen shows it: 850ms, 4.2s, 3m05s.
func Duration(d time.Duration) string {
	switch {
	case d < time.Second:
		return fmt.Sprintf("%dms", d.Milliseconds())
	case d < time.Minute:
		return fmt.Sprintf("%.1fs", d.Seconds())
	default:
		d = d.Round(time.Second)
		return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
	}
}

// Header is a command's first line: the brand mark, the command and what it acts on.
func (m Mode) Header(command, subject string) string {
	mark := "#"
	if m.Unicode {
		mark = "■"
	}
	line := m.Paint(ToneAmber, mark) + " " + m.Bold(m.Text(command))
	if subject != "" {
		line += " " + m.Paint(ToneMuted, m.Text(subject))
	}
	return line
}

// Next is the closing hint every success ends with: the command to run next.
func (m Mode) Next(command, why string) string {
	line := "  " + m.Glyph(GlyphNext) + " " + m.Paint(ToneText, m.Text(command))
	// The reason is dropped, never the command, when both do not fit on one line.
	if why != "" && Visible(line)+2+len([]rune(m.Text(why))) <= Width {
		line += "  " + m.Paint(ToneDim, m.Text(why))
	}
	return line
}

// Failure is an error said in three parts: what failed, why, and what to do about it.
type Failure struct {
	What string
	Why  string
	Fix  string // a command or action; empty when there is nothing the person can do
}

// RenderFailure lays out a failure on up to three lines.
func (m Mode) RenderFailure(f Failure) string {
	var b strings.Builder
	b.WriteString(m.Glyph(GlyphFail) + " " + m.Bold(m.Paint(ToneError, m.Text(f.What))))
	if f.Why != "" {
		b.WriteString("\n  " + m.Paint(ToneMuted, m.Text(f.Why)))
	}
	if f.Fix != "" {
		b.WriteString("\n" + m.Next(f.Fix, ""))
	}
	return b.String()
}

// Println writes one rendered line.
func Println(w io.Writer, line string) error {
	_, err := io.WriteString(w, line+"\n")
	return err
}

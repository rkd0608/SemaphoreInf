package term

import "strings"

// Cell is one table value and the tone it is shown in.
type Cell struct {
	Text string
	Tone Tone
}

// TextCell is a cell in the primary text tone.
func TextCell(text string) Cell { return Cell{Text: text, Tone: ToneText} }

// Table is rows under dim headings. Columns are as wide as their longest value; the last
// column takes what is left of the line and is cut to fit.
type Table struct {
	Headers []string
	Rows    [][]Cell
}

const (
	tableIndent = 2
	tableGap    = 3
)

// RenderTable lays the table out, one string per line, each at most Width columns.
func (m Mode) RenderTable(t Table) []string {
	columns := len(t.Headers)
	widths := make([]int, columns)
	for i, h := range t.Headers {
		widths[i] = len([]rune(m.Text(h)))
	}
	for _, row := range t.Rows {
		for i := 0; i < columns && i < len(row); i++ {
			if n := len([]rune(m.Text(row[i].Text))); n > widths[i] {
				widths[i] = n
			}
		}
	}
	// Leave the last column what remains; earlier columns are cut only if they alone overflow.
	used := tableIndent
	for i := 0; i < columns-1; i++ {
		if limit := Width - used - tableGap - 4; widths[i] > limit {
			widths[i] = max(limit, 1)
		}
		used += widths[i] + tableGap
	}
	if columns > 0 {
		widths[columns-1] = max(min(widths[columns-1], Width-used), 1)
	}
	line := func(cells []Cell, header bool) string {
		var b strings.Builder
		b.WriteString(strings.Repeat(" ", tableIndent))
		for i := 0; i < columns; i++ {
			cell := Cell{}
			if i < len(cells) {
				cell = cells[i]
			}
			text := m.Fit(m.Text(cell.Text), widths[i])
			tone := cell.Tone
			if header {
				tone = ToneDim
			}
			b.WriteString(m.Paint(tone, text))
			if i < columns-1 {
				b.WriteString(strings.Repeat(" ", widths[i]-len([]rune(text))+tableGap))
			}
		}
		return strings.TrimRight(b.String(), " ")
	}
	headers := make([]Cell, columns)
	for i, h := range t.Headers {
		headers[i] = Cell{Text: h}
	}
	out := []string{line(headers, true)}
	for _, row := range t.Rows {
		out = append(out, line(row, false))
	}
	return out
}

// Field is one labelled value of a card.
type Field struct {
	Label string
	Value string // already rendered; may carry colour
}

// cardLabel is the width labels are padded to, so values line up.
const cardLabel = 10

// RenderCard lays out labelled values, one per line, values aligned after the labels.
func (m Mode) RenderCard(fields []Field) []string {
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		label := m.Fit(m.Text(f.Label), cardLabel)
		pad := strings.Repeat(" ", cardLabel-len([]rune(label))+2)
		out = append(out, strings.TrimRight("  "+m.Paint(ToneDim, label)+pad+m.Text(f.Value), " "))
	}
	return out
}

// Meter draws used out of total as filled and empty cells (▰▱, or #- on plain streams),
// at most width cells. It returns "" when total is not positive.
func (m Mode) Meter(used, total, width int) string {
	if total <= 0 || width <= 0 {
		return ""
	}
	used = max(0, min(used, total))
	cells := min(total, width)
	filled := used * cells / total
	if used > 0 && filled == 0 {
		filled = 1
	}
	on, off := "#", "-"
	if m.Unicode {
		on, off = "▰", "▱"
	}
	return m.Paint(ToneAmber, strings.Repeat(on, filled)) + m.Paint(ToneDim, strings.Repeat(off, cells-filled))
}

// State is a coloured status dot and word: ● for live states, ○ for stopped ones.
func (m Mode) State(tone Tone, word string, live bool) string {
	dot := "o"
	if live {
		dot = "*"
	}
	if m.Unicode {
		dot = "○"
		if live {
			dot = "●"
		}
	}
	return m.Paint(tone, dot+" "+m.Text(word))
}

package term

import (
	"fmt"
	"strings"
)

// Tone is one colour of the Semafore palette.
type Tone int

const (
	ToneNone   Tone = iota
	ToneText        // primary text, #edebe5
	ToneMuted       // secondary text, #a9a79f
	ToneDim         // tertiary text, #8b8981
	ToneAmber       // something happening now, #f2b544
	ToneGreen       // done, #45bd82
	ToneRed         // brand and failure, #e5533d
	ToneBlue        // information, #6ea8f2
	ToneError       // error detail, #ff8a76
	ToneOrange      // spinner midpoint, #f08a3c
)

type rgb struct{ r, g, b uint8 }

// palette holds each tone's exact colour and its nearest xterm-256 index.
var palette = map[Tone]struct {
	exact rgb
	index uint8
}{
	ToneText:   {rgb{0xed, 0xeb, 0xe5}, 255},
	ToneMuted:  {rgb{0xa9, 0xa7, 0x9f}, 248},
	ToneDim:    {rgb{0x8b, 0x89, 0x81}, 245},
	ToneAmber:  {rgb{0xf2, 0xb5, 0x44}, 215},
	ToneGreen:  {rgb{0x45, 0xbd, 0x82}, 72},
	ToneRed:    {rgb{0xe5, 0x53, 0x3d}, 167},
	ToneBlue:   {rgb{0x6e, 0xa8, 0xf2}, 75},
	ToneError:  {rgb{0xff, 0x8a, 0x76}, 210},
	ToneOrange: {rgb{0xf0, 0x8a, 0x3c}, 209},
}

const reset = "\x1b[0m"

// Paint wraps s in the tone's colour when the mode allows colour.
func (m Mode) Paint(tone Tone, s string) string {
	if !m.Color || tone == ToneNone || s == "" {
		return s
	}
	c, ok := palette[tone]
	if !ok {
		return s
	}
	if m.TrueColor {
		return fmt.Sprintf("\x1b[38;2;%d;%d;%dm%s%s", c.exact.r, c.exact.g, c.exact.b, s, reset)
	}
	return fmt.Sprintf("\x1b[38;5;%dm%s%s", c.index, s, reset)
}

// Bold sets s in bold when the mode allows colour.
func (m Mode) Bold(s string) string {
	if !m.Color || s == "" {
		return s
	}
	return "\x1b[1m" + s + reset
}

// Glyph is a status marker with a Unicode form and an ASCII fallback.
type Glyph int

const (
	GlyphDone   Glyph = iota // ✓ +
	GlyphActive              // ● *
	GlyphFail                // ✗ x
	GlyphWarn                // ! !
	GlyphNext                // › >
	GlyphSkip                // – -
)

var glyphs = map[Glyph]struct {
	unicode, ascii string
	tone           Tone
}{
	GlyphDone:   {"✓", "+", ToneGreen},
	GlyphActive: {"●", "*", ToneAmber},
	GlyphFail:   {"✗", "x", ToneRed},
	GlyphWarn:   {"!", "!", ToneAmber},
	GlyphNext:   {"›", ">", ToneDim},
	GlyphSkip:   {"–", "-", ToneDim},
}

// Glyph returns the coloured marker in the form the mode can show.
func (m Mode) Glyph(g Glyph) string {
	spec := glyphs[g]
	text := spec.ascii
	if m.Unicode {
		text = spec.unicode
	}
	return m.Paint(spec.tone, text)
}

// asciiText replaces the few non-ASCII marks sema-app writes in text, for plain streams.
var asciiText = strings.NewReplacer("→", "->", "←", "<-", "·", "-", "…", "...", "—", "-", "–", "-", "×", "x", "●", "*", "○", "o", "▰", "#", "▱", "-", "■", "#", "□", "-", "↗", "->")

// Text returns s in the form the mode can show: unchanged on Unicode streams, with its
// arrows, dots and ellipses spelt in ASCII otherwise.
func (m Mode) Text(s string) string {
	if m.Unicode {
		return s
	}
	return asciiText.Replace(s)
}

// Visible is the number of terminal columns s takes, ignoring ANSI escape sequences.
// Every glyph and character sema-app prints is one column wide.
func Visible(s string) int {
	n, escape := 0, false
	for _, r := range s {
		switch {
		case escape:
			if r >= '@' && r <= '~' && r != '[' {
				escape = false
			}
		case r == '\x1b':
			escape = true
		default:
			n++
		}
	}
	return n
}

// Fit shortens plain text to at most width columns, marking the cut with … (or ...).
func (m Mode) Fit(s string, width int) string {
	runes := []rune(s)
	if len(runes) <= width {
		return s
	}
	mark := "..."
	if m.Unicode {
		mark = "…"
	}
	keep := width - len([]rune(mark))
	if keep < 0 {
		keep = 0
	}
	return strings.TrimRight(string(runes[:keep]), " ") + mark
}

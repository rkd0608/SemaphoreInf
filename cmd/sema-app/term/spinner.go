package term

import (
	"io"
	"strings"
	"sync"
	"time"
)

// The signal-lamp spinner: four cells that fill left to right, each lit cell taking the
// next colour of the blue, amber, orange, red ramp. ASCII terminals get -\|/.
var (
	lampTones   = []Tone{ToneBlue, ToneAmber, ToneOrange, ToneRed}
	asciiFrames = []string{"-", "\\", "|", "/"}
)

const lampCells = 4

// Frame is the spinner's i-th frame in the mode's form.
func (m Mode) Frame(i int) string {
	if !m.Unicode {
		return asciiFrames[i%len(asciiFrames)]
	}
	// Frames 0..4 fill the cells, 5..7 empty them again from the left.
	cycle := 2 * lampCells
	step := i % cycle
	var b strings.Builder
	for cell := 0; cell < lampCells; cell++ {
		lit := cell < step
		if step > lampCells {
			lit = cell >= step-lampCells && cell < lampCells
		}
		if lit {
			b.WriteString(m.Paint(lampTones[cell], "▰"))
		} else {
			b.WriteString(m.Paint(ToneDim, "▱"))
		}
	}
	return b.String()
}

// Spinner redraws one status line on an interactive stream until Stop. On a plain stream
// it prints the label once and Stop prints the final line, so logs stay readable.
type Spinner struct {
	mode  Mode
	out   io.Writer
	mu    sync.Mutex // guards label and writes to out
	label string
	every time.Duration
	stop  chan struct{}
	done  sync.WaitGroup
	once  sync.Once
}

// Spin starts a spinner for label.
func (m Mode) Spin(out io.Writer, label string) *Spinner {
	s := &Spinner{mode: m, out: out, label: label, every: 120 * time.Millisecond, stop: make(chan struct{})}
	if !m.Interactive {
		_ = Println(out, "  "+m.Glyph(GlyphActive)+" "+m.Text(label))
		return s
	}
	s.done.Add(1)
	go s.loop()
	return s
}

func (s *Spinner) loop() {
	defer s.done.Done()
	ticker := time.NewTicker(s.every)
	defer ticker.Stop()
	for i := 0; ; i++ {
		s.mu.Lock()
		_, _ = io.WriteString(s.out, "\r\x1b[2K  "+s.mode.Frame(i)+" "+s.mode.Paint(ToneText, s.mode.Fit(s.mode.Text(s.label), Width-8)))
		s.mu.Unlock()
		select {
		case <-s.stop:
			return
		case <-ticker.C:
		}
	}
}

// SetLabel changes what the spinner says it is doing. On a plain stream the new label is
// printed as its own line only when it differs, so logs record each stage once.
func (s *Spinner) SetLabel(label string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if label == s.label {
		return
	}
	s.label = label
	if !s.mode.Interactive {
		_ = Println(s.out, "    "+s.mode.Text(label))
	}
}

// Println prints a finished line above the spinner without disturbing it.
func (s *Spinner) Println(line string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.mode.Interactive {
		_, _ = io.WriteString(s.out, "\r\x1b[2K")
	}
	_ = Println(s.out, line)
}

// Stop ends the spinner and replaces its line with final (an already rendered line).
func (s *Spinner) Stop(final string) {
	s.once.Do(func() {
		close(s.stop)
		s.done.Wait()
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.mode.Interactive {
			_, _ = io.WriteString(s.out, "\r\x1b[2K")
		}
		if final != "" {
			_ = Println(s.out, final)
		}
	})
}

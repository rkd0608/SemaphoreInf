package main

import (
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/semaphoreinf/platform/cmd/sema-app/term"
)

// deployView prints `sema-app deploy`. A terminal gets steps with a spinner and measured
// timings. Any other writer gets exactly the historical plain lines, which scripts and
// tests read.
type deployView struct {
	mode term.Mode
	out  io.Writer
}

// modeWriter lets a test give a writer a terminal mode.
type modeWriter interface{ termMode() term.Mode }

func newDeployView(out io.Writer) deployView {
	mode := term.Plain
	if w, ok := out.(modeWriter); ok {
		mode = w.termMode()
	} else if f, ok := out.(*os.File); ok {
		mode = term.Detect(f, os.Getenv)
	}
	return deployView{mode: mode, out: out}
}

func (v deployView) styled() bool { return v.mode != term.Plain }

// plain prints a historical line; styled output says the same thing as a step instead.
func (v deployView) plain(format string, args ...any) {
	if !v.styled() {
		say(v.out, format, args...)
	}
}

func (v deployView) line(s string) {
	if v.styled() {
		_ = term.Println(v.out, s)
	}
}

// step prints a finished step that took no measurable time of its own.
func (v deployView) step(glyph term.Glyph, label, detail string) {
	v.line(v.mode.Render(term.Step{Glyph: glyph, Label: label, Detail: detail}))
}

// deployTask is one step in progress: a spinner on a terminal, the plain line elsewhere.
type deployTask struct {
	view   deployView
	active string
	spin   *term.Spinner
	began  time.Time
}

func (v deployView) start(active, plainLine string) *deployTask {
	t := &deployTask{view: v, active: active, began: time.Now()}
	if v.styled() {
		t.spin = v.mode.Spin(v.out, active)
	} else if plainLine != "" {
		say(v.out, "%s", plainLine)
	}
	return t
}

func (t *deployTask) status(label string) {
	if t != nil && t.spin != nil {
		t.spin.SetLabel(label)
	}
}

func (t *deployTask) println(line string) {
	if t != nil && t.spin != nil {
		t.spin.Println(line)
	}
}

// end replaces the spinner with the outcome and how long the step took.
func (t *deployTask) end(err error, done, detail string) {
	if t == nil || t.spin == nil {
		return
	}
	step := term.Step{Glyph: term.GlyphDone, Label: done, Detail: detail, Elapsed: time.Since(t.began)}
	if err != nil {
		step.Glyph, step.Label, step.Detail = term.GlyphFail, t.active, "failed"
	}
	t.spin.Stop(t.view.mode.Render(step))
}

// stopped ends a step the person interrupted; the work it started carries on.
func (t *deployTask) stopped(detail string) {
	if t == nil || t.spin == nil {
		return
	}
	t.spin.Stop(t.view.mode.Render(term.Step{Glyph: term.GlyphWarn, Label: "Stopped waiting", Detail: detail, Elapsed: time.Since(t.began)}))
}

// deployMeasured is what the real deploy steps measured while they ran. Test fakes do not
// provide it, so their deploys show steps without details rather than invented ones.
type deployMeasured struct {
	buildLog    io.Writer    // BuildKit's plain log; nil keeps it on stderr
	buildStatus func(string) // the build stage running now
	buildSteps  int
	buildCached int
	buildTail   []string // the end of a hidden build log, for a failed build
	upload      *artifactUploadReport
}

type deployMeasures interface{ measures() *deployMeasured }

func measuredBy(steps deploySteps) *deployMeasured {
	if m, ok := steps.(deployMeasures); ok {
		return m.measures()
	}
	return nil
}

func (m *deployMeasured) buildDetail() string {
	if m == nil || m.buildSteps == 0 {
		return ""
	}
	return fmt.Sprintf("%d steps, %d cached", m.buildSteps, m.buildCached)
}

// uploadDetail states how many bytes the bundle has, how many this run sent and how many
// the API already held when it started.
func (m *deployMeasured) uploadDetail() string {
	if m == nil || m.upload == nil {
		return ""
	}
	var total, held int64
	for _, file := range m.upload.InitialFiles {
		total += file.Size
		held += file.Offset
	}
	switch {
	case m.upload.InitialComplete || (total > 0 && held == total && m.upload.AcceptedBytes == 0):
		return byteSize(total) + ", all already uploaded"
	case held == 0:
		return byteSize(total) + " sent"
	default:
		return fmt.Sprintf("%s, %s sent, %s already uploaded", byteSize(total), byteSize(m.upload.AcceptedBytes), byteSize(held))
	}
}

// byteSize is a decimal size: 950 B, 12.4 MB, 1.20 GB.
func byteSize(n int64) string {
	const unit = 1000
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	value, suffix := float64(n), "kMGTP"
	i := -1
	for value >= unit && i < len(suffix)-1 {
		value /= unit
		i++
	}
	format := "%.1f %cB"
	if suffix[i] != 'k' && value < 10 {
		format = "%.2f %cB"
	}
	return fmt.Sprintf(format, value, suffix[i])
}

// shortDigest keeps "sha256:" and 12 hex digits of a reference's digest.
func shortDigest(ref string) string {
	if i := strings.LastIndex(ref, "@"); i >= 0 {
		ref = ref[i+1:]
	}
	if strings.HasPrefix(ref, "sha256:") && len(ref) > 19 {
		return ref[:19]
	}
	return ref
}

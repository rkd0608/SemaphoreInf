package term

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var update = flag.Bool("update", false, "rewrite testdata golden files")

func env(pairs ...string) func(string) string {
	values := map[string]string{}
	for i := 0; i+1 < len(pairs); i += 2 {
		values[pairs[i]] = pairs[i+1]
	}
	return func(name string) string { return values[name] }
}

func TestForTerminal(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  func(string) string
		want Mode
	}{
		{"default", env("LANG", "en_US.UTF-8"), Mode{Interactive: true, Color: true, Unicode: true}},
		{"truecolor", env("COLORTERM", "truecolor"), Mode{Interactive: true, Color: true, TrueColor: true, Unicode: true}},
		{"no color", env("NO_COLOR", "1"), Mode{Interactive: true, Unicode: true}},
		{"empty NO_COLOR is unset", env("NO_COLOR", ""), Mode{Interactive: true, Color: true, Unicode: true}},
		{"dumb", env("TERM", "dumb", "COLORTERM", "truecolor"), Plain},
		{"ci", env("CI", "true"), Mode{Color: true, Unicode: true}},
		{"C locale", env("LANG", "C"), Mode{Interactive: true, Color: true}},
		{"LC_ALL wins", env("LC_ALL", "C", "LANG", "en_US.UTF-8"), Mode{Interactive: true, Color: true}},
	} {
		if got := ForTerminal(tc.env); got != tc.want {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

// A pipe or file is never a terminal, whatever the environment says.
func TestDetectPlainForPipesAndFiles(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	file, err := os.Create(filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	devNull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer devNull.Close()
	force := env("COLORTERM", "truecolor", "LANG", "en_US.UTF-8")
	for _, f := range []*os.File{w, file, devNull, nil} {
		if got := Detect(f, force); got != Plain {
			t.Errorf("Detect(%v) = %+v, want plain", f, got)
		}
	}
}

func TestPlainHasNoEscapes(t *testing.T) {
	out := screen(Plain)
	if strings.Contains(out, "\x1b") {
		t.Fatalf("plain output has escape codes:\n%q", out)
	}
	for _, r := range out {
		if r > 0x7e && r != '\n' {
			t.Fatalf("plain output has non-ASCII %q:\n%s", r, out)
		}
	}
}

func TestLinesFitWidth(t *testing.T) {
	long := strings.Repeat("weights ", 20)
	for _, mode := range []Mode{Plain, {Color: true, Unicode: true}, {Color: true, TrueColor: true, Unicode: true}} {
		for _, step := range []Step{
			{GlyphDone, long, long, 3*time.Minute + 5*time.Second},
			{GlyphActive, "Build", long, 0},
		} {
			if n := Visible(mode.Render(step)); n > Width {
				t.Errorf("%+v: %d columns", mode, n)
			}
		}
	}
}

func TestDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{
		850 * time.Millisecond:                  "850ms",
		4200 * time.Millisecond:                 "4.2s",
		3*time.Minute + 5*time.Second:           "3m05s",
		12*time.Minute + 59*time.Second + 600e6: "13m00s",
	} {
		if got := Duration(d); got != want {
			t.Errorf("Duration(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestSpinnerFrames(t *testing.T) {
	mode := Mode{Unicode: true}
	var got []string
	for i := 0; i < 9; i++ {
		got = append(got, mode.Frame(i))
	}
	want := "▱▱▱▱ ▰▱▱▱ ▰▰▱▱ ▰▰▰▱ ▰▰▰▰ ▱▰▰▰ ▱▱▰▰ ▱▱▱▰ ▱▱▱▱"
	if strings.Join(got, " ") != want {
		t.Fatalf("frames = %s\nwant     %s", strings.Join(got, " "), want)
	}
	if Plain.Frame(5) != "\\" {
		t.Fatalf("ascii frame = %q", Plain.Frame(5))
	}
}

// A spinner on a plain stream prints its label once and its final line, nothing else.
func TestSpinnerPlain(t *testing.T) {
	var out bytes.Buffer
	s := Plain.Spin(&out, "Uploading weights")
	time.Sleep(20 * time.Millisecond)
	final := Plain.Render(Step{GlyphDone, "Uploaded weights", "2 files", time.Second})
	s.Stop(final)
	s.Stop("again") // a second Stop is a no-op
	want := "  * Uploading weights\n" + final + "\n"
	if Visible(final) != Width || !strings.HasSuffix(final, " 1.0s") {
		t.Fatalf("final line %q is %d columns", final, Visible(final))
	}
	if out.String() != want {
		t.Fatalf("got %q\nwant %q", out.String(), want)
	}
}

func TestSpinnerInteractiveClearsItsLine(t *testing.T) {
	var out lockedBuffer
	mode := Mode{Interactive: true, Unicode: true}
	s := mode.Spin(&out, "Building")
	time.Sleep(30 * time.Millisecond)
	s.Stop("done")
	text := out.String()
	if !strings.HasPrefix(text, "\r\x1b[2K  ") || !strings.HasSuffix(text, "\r\x1b[2Kdone\n") {
		t.Fatalf("spinner output %q", text)
	}
}

// screen renders a representative deploy in the mode. Values are fixed inputs to the
// renderer, not product data: commands supply measured values at run time.
func screen(m Mode) string {
	lines := []string{
		m.Header("deploy", "echo → org_7f3a"),
		m.Render(Step{GlyphDone, "Validated app.json", "port 8080 · websocket", 120 * time.Millisecond}),
		m.Render(Step{GlyphDone, "Built image", "12 layers, 9 cached", 41*time.Second + 300*time.Millisecond}),
		m.Render(Step{GlyphDone, "Uploaded weights", "1.2 GB, 0 B new (reused)", 2100 * time.Millisecond}),
		m.Render(Step{GlyphActive, "Starting replica", "waiting for /healthz", 0}),
		m.Render(Step{GlyphWarn, "Slow pull", "image pull is taking longer than usual", 3*time.Minute + 5*time.Second}),
		m.Next("sema-app connect", "try it once"),
		"",
		m.RenderFailure(Failure{
			What: "echo did not become ready",
			Why:  "/healthz returned 503 for 5m00s",
			Fix:  "sema-app app diagnostics --name echo",
		}),
		"spinner: " + m.Frame(0) + " " + m.Frame(2) + " " + m.Frame(4),
		"",
	}
	lines = append(lines, m.RenderCard([]Field{
		{"Workers", m.State(ToneGreen, "2 ready", true) + " " + m.Paint(ToneDim, "· max 4")},
		{"Slots", m.Meter(3, 4, 4) + "  " + m.Paint(ToneText, "1 of 4 free")},
		{"A very long label", "cut"},
	})...)
	lines = append(lines, m.RenderTable(Table{
		Headers: []string{"APP", "STATUS", "SESSIONS"},
		Rows: [][]Cell{
			{TextCell("my-app"), {"● serving", ToneGreen}, TextCell("1")},
			{TextCell("voice-agent"), {"○ suspended", ToneDim}, TextCell(strings.Repeat("long ", 30))},
		},
	})...)
	lines = append(lines, m.Meter(0, 4, 8)+" "+m.Meter(40, 40, 8)+" "+m.Meter(1, 100, 8))
	return strings.Join(lines, "\n") + "\n"
}

func TestGoldenScreens(t *testing.T) {
	for name, mode := range map[string]Mode{
		"plain":     Plain,
		"nocolor":   {Interactive: true, Unicode: true},
		"color256":  {Interactive: true, Color: true, Unicode: true},
		"truecolor": {Interactive: true, Color: true, TrueColor: true, Unicode: true},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join("testdata", name+".golden")
			got := screen(mode)
			if *update {
				if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("%v (run go test ./cmd/sema-app/term -update)", err)
			}
			if got != string(want) {
				t.Fatalf("%s differs from golden:\n%s\nwant:\n%s", name, got, want)
			}
		})
	}
}

func TestSpinnerPlainLabelsAndLines(t *testing.T) {
	var out bytes.Buffer
	s := Plain.Spin(&out, "Waiting")
	s.SetLabel("starting: pulling image")
	s.SetLabel("starting: pulling image") // unchanged: not repeated
	s.Println("  ! replica failed")
	s.Stop("")
	want := "  * Waiting\n    starting: pulling image\n  ! replica failed\n"
	if out.String() != want {
		t.Fatalf("got %q\nwant %q", out.String(), want)
	}
}

func TestSpinnerInteractiveConcurrentUpdates(t *testing.T) {
	var out lockedBuffer
	s := Mode{Interactive: true, Unicode: true}.Spin(&out, "a")
	for i := 0; i < 20; i++ {
		s.SetLabel(strings.Repeat("b", i))
		s.Println("line")
	}
	s.Stop("end")
	if !strings.HasSuffix(out.String(), "end\n") {
		t.Fatalf("output %q", out.String())
	}
}

// ReadHidden reads only from a terminal; anything else is left to the caller's plain read.
func TestReadHiddenRefusesPipes(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close(); _ = w.Close() }()
	var prompt strings.Builder
	if _, err := ReadHidden(r, &prompt, "Value: ", 16); err == nil || prompt.Len() != 0 {
		t.Fatalf("pipe: err %v, prompt %q", err, prompt.String())
	}
}

package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"strings"

	appstarter "github.com/semaphoreinf/platform/apps"
	"github.com/semaphoreinf/platform/cmd/sema-app/term"
)

// starterFiles says what each file a starter writes is for. A file not listed is shown
// without a note.
var starterFiles = map[string]string{
	"app.json":         "image, protocol, health and scaling",
	"server.py":        "the WebSocket echo server",
	"Dockerfile":       "builds the image from server.py",
	"image-proof.json": "pins the base image by digest",
	"README.md":        "what each file does",
	"client.sh":        "tests it against fixture.json",
	"fixture.json":     "messages to send and the replies to expect",
	"fetch-weights.sh": "downloads the pinned model into ./weights",
	"request.sh":       "streams one completion from the deployed app",
}

var starters = []struct{ name, about string }{
	{"echo", "WebSocket echo · CPU · runs anywhere"},
	{"llm", "vLLM over streaming HTTP · GPU"},
}

func flagSet(flags *flag.FlagSet, name string) bool {
	set := false
	flags.Visit(func(f *flag.Flag) { set = set || f.Name == name })
	return set
}

// askStarter asks which starter to use. Enter keeps the first; a name or number picks one.
func askStarter(m term.Mode, in io.Reader, out io.Writer) (string, error) {
	lines := []string{m.Glyph(term.GlyphWarn) + " " + m.Bold("Pick a starter")}
	for i, s := range starters {
		lines = append(lines, fmt.Sprintf("    %s %s  %s", m.Paint(term.ToneAmber, fmt.Sprint(i+1)), m.Paint(term.ToneText, fmt.Sprintf("%-5s", s.name)), m.Paint(term.ToneMuted, m.Text(s.about))))
	}
	_, _ = fmt.Fprint(out, strings.Join(lines, "\n")+"\n  "+m.Paint(term.ToneDim, "Number or name [1]: "))
	answer, err := bufio.NewReader(io.LimitReader(in, 64)).ReadString('\n')
	if err != nil && answer == "" {
		return "", usageError("no starter picked; pass --template echo or --template llm")
	}
	answer = strings.TrimSpace(answer)
	for i, s := range starters {
		if answer == "" && i == 0 || answer == fmt.Sprint(i+1) || answer == s.name {
			return s.name, nil
		}
	}
	return "", usageError(fmt.Sprintf("%q is not a starter; pass --template echo or --template llm", answer))
}

// initScreen shows what init wrote, as a tree with a note per file, and the next steps.
func initScreen(m term.Mode, dir, template string, files []appstarter.File) []string {
	lines := []string{m.Glyph(term.GlyphDone) + " " + m.Paint(term.ToneText, "Created ") + m.Bold(dir+"/") + "  " + m.Paint(term.ToneDim, m.Text(template+" starter · "+plural(len(files), "file")))}
	branch, last := "├─ ", "└─ "
	if !m.Unicode {
		branch, last = "|- ", "`- "
	}
	for i, f := range files {
		mark := branch
		if i == len(files)-1 {
			mark = last
		}
		line := "    " + m.Paint(term.ToneDim, mark) + m.Paint(term.ToneText, fmt.Sprintf("%-18s", f.Name))
		if note := starterFiles[f.Name]; note != "" {
			line += m.Paint(term.ToneMuted, note)
		}
		lines = append(lines, strings.TrimRight(line, " "))
	}
	lines = append(lines, "")
	if template == "llm" {
		return append(lines, m.Next("cd "+dir+" && ./fetch-weights.sh", "download the model"), m.Next("sema-app deploy", "ship it to a GPU"))
	}
	return append(lines, m.Next("cd "+dir+" && sema-app run", "run it here"), m.Next("sema-app deploy", "then ship it"))
}

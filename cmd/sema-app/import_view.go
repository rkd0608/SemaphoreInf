package main

import (
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/semaphoreinf/platform/cmd/sema-app/term"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// importView is artifact import at a terminal: a line that follows the durable job's
// copied bytes, then what it imported. Nil on a plain stream or with --output json.
type importView struct {
	m        term.Mode
	out      io.Writer
	total    int64
	files    int
	revision string
	spin     *term.Spinner
	start    time.Time
}

func newImportView(out io.Writer, asJSON bool, app string, request appdir.ArtifactImportRequest) *importView {
	m := writerMode(out)
	if asJSON || !m.Interactive {
		return nil
	}
	v := &importView{m: m, out: out, files: len(request.Manifest.Files), revision: request.SourceRevision, start: time.Now()}
	for _, f := range request.Manifest.Files {
		v.total += f.Size
	}
	_ = term.Println(out, m.Header("artifact import", app+m.Text(" · "+short(v.revision, 12)))+"\n")
	_ = term.Println(out, m.Render(term.Step{Glyph: term.GlyphDone, Label: "Resolved", Detail: fmt.Sprintf("%s · %s · revision pinned", plural(v.files, "file"), byteSize(v.total))}))
	return v
}

func (v *importView) started(job appdir.ArtifactImport) {
	_ = term.Println(v.out, "  "+v.m.Paint(term.ToneDim, "Ctrl-C stops watching; the import keeps going."))
	v.spin = v.m.Spin(v.out, v.label(job))
}

// update is called after every poll of the job.
func (v *importView) update(job appdir.ArtifactImport) {
	if v != nil && v.spin != nil {
		v.spin.SetLabel(v.label(job))
	}
}

func (v *importView) label(job appdir.ArtifactImport) string {
	done := job.DownloadedBytes + job.ReusedBytes
	if v.total <= 0 || job.State == "queued" {
		return "Copying · " + job.State + " · " + job.ID
	}
	return fmt.Sprintf("Copying · %s of %s · %s", byteSize(done), byteSize(v.total), job.ID)
}

func (v *importView) finish(job appdir.ArtifactImport, err error) error {
	elapsed := time.Since(v.start)
	if v.spin == nil {
		return err
	}
	if err != nil {
		v.spin.Stop(v.m.Render(term.Step{Glyph: term.GlyphFail, Label: "Copy", Detail: job.ID + " " + job.State, Elapsed: elapsed}))
		return err
	}
	detail := byteSize(job.DownloadedBytes) + " downloaded"
	if job.ReusedBytes > 0 {
		detail += " · " + byteSize(job.ReusedBytes) + " already stored"
	}
	attempts := ""
	if job.Attempt > 1 {
		attempts = " · " + plural(job.Attempt, "attempt")
	}
	v.spin.Stop(strings.Join([]string{
		v.m.Render(term.Step{Glyph: term.GlyphDone, Label: "Copied", Detail: detail, Elapsed: elapsed}),
		v.m.Render(term.Step{Glyph: term.GlyphDone, Label: "Verified", Detail: "manifest " + short(job.ArtifactID, 19) + attempts}),
		"", v.m.Next("sema-app artifact import-status --job "+job.ID, ""),
	}, "\n"))
	return nil
}

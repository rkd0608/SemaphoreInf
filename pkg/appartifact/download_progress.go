package appartifact

import (
	"context"
	"io"
)

type downloadProgressKey struct{}

// WithDownloadProgress makes weight downloads under ctx report every byte written, so a worker
// can tell the platform how far its download has come. report must be safe to call often; it
// receives the number of bytes just written.
func WithDownloadProgress(ctx context.Context, report func(int64)) context.Context {
	if report == nil {
		return ctx
	}
	return context.WithValue(ctx, downloadProgressKey{}, report)
}

// progressWriter wraps out with the context's progress report, if any.
func progressWriter(ctx context.Context, out io.Writer) io.Writer {
	report, _ := ctx.Value(downloadProgressKey{}).(func(int64))
	if report == nil {
		return out
	}
	return countingWriter{out: out, report: report}
}

type countingWriter struct {
	out    io.Writer
	report func(int64)
}

func (w countingWriter) Write(p []byte) (int, error) {
	n, err := w.out.Write(p)
	if n > 0 {
		w.report(int64(n))
	}
	return n, err
}

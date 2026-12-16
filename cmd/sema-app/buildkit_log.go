package main

import (
	"bytes"
	"io"
	"regexp"
	"strings"
	"sync"
)

// buildKitLog reads BuildKit's --progress=plain log as it streams. It counts the
// Dockerfile steps and the ones BuildKit answered from its cache, reports the step
// running now, forwards the log unchanged, and keeps its last lines for a failure.
type buildKitLog struct {
	forward io.Writer    // receives the log unchanged; nil drops it
	onStep  func(string) // the step BuildKit started, e.g. "[2/4] RUN pip install -r req.txt"
	mu      sync.Mutex
	partial []byte
	steps   map[string]bool // vertex number -> cached
	tail    []string
}

const buildLogTail = 20

var (
	// "#7 [2/4] RUN pip install" and "#7 [build 2/4] RUN …": a numbered Dockerfile step.
	buildKitStep = regexp.MustCompile(`^#(\d+) \[(?:[^\]]* )?\d+/\d+\] (.*)$`)
	buildKitDone = regexp.MustCompile(`^#(\d+) CACHED$`)
	// The bracket text of a step line, for the live label.
	buildKitLabel = regexp.MustCompile(`^#\d+ (\[[^\]]*\] .*)$`)
)

func newBuildKitLog(forward io.Writer, onStep func(string)) *buildKitLog {
	return &buildKitLog{forward: forward, onStep: onStep, steps: map[string]bool{}}
}

func (b *buildKitLog) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.forward != nil {
		if _, err := b.forward.Write(p); err != nil {
			return 0, err
		}
	}
	b.partial = append(b.partial, p...)
	for {
		i := bytes.IndexByte(b.partial, '\n')
		if i < 0 {
			break
		}
		b.line(strings.TrimRight(string(b.partial[:i]), "\r"))
		b.partial = b.partial[i+1:]
	}
	return len(p), nil
}

func (b *buildKitLog) line(line string) {
	b.tail = append(b.tail, line)
	if len(b.tail) > buildLogTail {
		b.tail = b.tail[len(b.tail)-buildLogTail:]
	}
	if m := buildKitStep.FindStringSubmatch(line); m != nil {
		if _, seen := b.steps[m[1]]; !seen {
			b.steps[m[1]] = false
			if b.onStep != nil {
				b.onStep(buildKitLabel.FindStringSubmatch(line)[1])
			}
		}
		return
	}
	if m := buildKitDone.FindStringSubmatch(line); m != nil {
		if _, isStep := b.steps[m[1]]; isStep {
			b.steps[m[1]] = true
		}
	}
}

// stats returns the Dockerfile steps seen and how many came from the cache.
func (b *buildKitLog) stats() (steps, cached int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, hit := range b.steps {
		steps++
		if hit {
			cached++
		}
	}
	return steps, cached
}

// lastLines returns the end of the log, for a build that failed with its log hidden.
func (b *buildKitLog) lastLines() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.tail...)
}

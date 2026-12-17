package agent

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// Followed container output (ADR-103, P22-A6).

// OutputLine is one line a replica wrote.
type OutputLine struct {
	At     time.Time
	Stream string // stdout or stderr
	Text   string
}

// maxFollowLine is the longest line kept whole from the runtime; the rest of a longer line is
// discarded here, and the directory cuts further to its own limit.
const maxFollowLine = 16 << 10

// FollowOutput follows the replica's container output from since (zero: from the start) until
// ctx ends or the container stops. emit receives each line with the container ID as the process
// incarnation; calls are never concurrent.
func (r *AppReplica) FollowOutput(ctx context.Context, since time.Time, emit func(incarnation string, line OutputLine)) error {
	secretBearing, docker := r.opts.LoadSecrets != nil, r.opts.Docker
	var container string
	if r.mu.TryLock() {
		container = r.container
		r.mu.Unlock()
	} else if started := r.started.Load(); started != nil {
		// A long start or recycle holds the replica; follow the container it already created.
		container = *started
	} else {
		return errors.New("app replica: busy")
	}
	if secretBearing {
		return errors.New("app replica: output capture is disabled for local secret-bearing containers")
	}
	if container == "" {
		return errors.New("app replica: no container")
	}
	args := []string{"logs", "--follow", "--timestamps"}
	if !since.IsZero() {
		args = append(args, "--since", since.UTC().Format(time.RFC3339Nano))
	}
	cmd := exec.CommandContext(ctx, docker, append(args, container)...)
	cmd.Env = dockerCommandEnvironment()
	cmd.WaitDelay = time.Second
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("container log operation failed: %w", err)
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for stream, pipe := range map[string]io.Reader{"stdout": stdout, "stderr": stderr} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			readOutputLines(pipe, func(text string) {
				line := parseTimestamped(stream, text)
				mu.Lock()
				defer mu.Unlock()
				emit(container, line)
			})
		}()
	}
	wg.Wait()
	if err := cmd.Wait(); err != nil && ctx.Err() == nil {
		return fmt.Errorf("container log follow ended: %w", err)
	}
	return nil
}

// readOutputLines calls fn for each line of r, keeping at most maxFollowLine bytes of a line.
func readOutputLines(r io.Reader, fn func(string)) {
	br := bufio.NewReaderSize(r, 32<<10)
	var line []byte
	for {
		part, isPrefix, err := br.ReadLine()
		if len(part) > 0 && len(line) < maxFollowLine {
			line = append(line, part[:min(len(part), maxFollowLine-len(line))]...)
		}
		if err != nil {
			if len(line) > 0 {
				fn(string(line))
			}
			return
		}
		if !isPrefix {
			fn(string(line))
			line = line[:0]
		}
	}
}

// parseTimestamped splits the runtime's "RFC3339Nano text" prefix; a line without one is
// stamped now.
func parseTimestamped(stream, raw string) OutputLine {
	raw = strings.TrimSuffix(raw, "\r")
	if stamp, text, ok := strings.Cut(raw, " "); ok {
		if at, err := time.Parse(time.RFC3339Nano, stamp); err == nil {
			return OutputLine{At: at, Stream: stream, Text: text}
		}
	}
	return OutputLine{At: time.Now(), Stream: stream, Text: raw}
}

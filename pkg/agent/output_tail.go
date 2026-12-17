package agent

import "sync"

// outputTail keeps the most recent bytes a replica's process wrote to stdout and stderr, read
// straight from the attached runtime. It does not depend on the container still existing, its
// log driver or the replica's lock, so a replica that crashes during a long start still has its
// last output for the startup failure report and live logs.
type outputTail struct {
	mu  sync.Mutex
	buf replicaLogTail
}

func newOutputTail(limit int) *outputTail {
	return &outputTail{buf: make(replicaLogTail, 0, limit)}
}

func (t *outputTail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.buf.Write(p)
}

// String returns a copy of the kept bytes.
func (t *outputTail) String() string {
	if t == nil {
		return ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}

// Reset forgets the kept bytes, so a new container never reports an earlier one's output.
func (t *outputTail) Reset() {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = t.buf[:0]
}

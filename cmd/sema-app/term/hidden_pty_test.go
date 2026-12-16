//go:build darwin || linux

package term

import (
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// A secret typed at a real (pseudo) terminal is read, and the terminal does not echo it.
func TestReadHiddenDoesNotEcho(t *testing.T) {
	master, slave := openPTY(t)
	defer func() { _ = master.Close(); _ = slave.Close() }()
	if !IsTerminal(slave) {
		t.Fatal("the pty side is not a terminal")
	}
	got := make(chan string, 1)
	go func() {
		var prompt strings.Builder
		value, err := ReadHidden(slave, &prompt, "Value: ", 64)
		if err != nil {
			got <- "error: " + err.Error()
			return
		}
		got <- value
	}()
	time.Sleep(100 * time.Millisecond) // let echo be switched off before typing
	if _, err := master.WriteString("s3cret-value\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case v := <-got:
		if v != "s3cret-value" {
			t.Fatalf("read %q", v)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no value read")
	}
	// Whatever the terminal echoed is readable on the master side; it must not hold the value.
	echoed := make([]byte, 256)
	n := 0
	fds := []unix.PollFd{{Fd: int32(master.Fd()), Events: unix.POLLIN}}
	if ready, _ := unix.Poll(fds, 200); ready > 0 {
		n, _ = unix.Read(int(master.Fd()), echoed)
	}
	if strings.Contains(string(echoed[:max(n, 0)]), "s3cret") {
		t.Fatalf("the terminal echoed the secret: %q", echoed[:n])
	}
	// Echo is back on afterwards, and the same check sees it: typing now is echoed.
	state, err := unix.IoctlGetTermios(int(slave.Fd()), getTermios)
	if err != nil || state.Lflag&unix.ECHO == 0 {
		t.Fatalf("echo not restored: %v", err)
	}
	if _, err := master.WriteString("visible\n"); err != nil {
		t.Fatal(err)
	}
	if ready, _ := unix.Poll(fds, 2000); ready > 0 {
		n, _ = unix.Read(int(master.Fd()), echoed)
	}
	if !strings.Contains(string(echoed[:max(n, 0)]), "visible") {
		t.Fatalf("control: echo was not observed after restore: %q", echoed[:max(n, 0)])
	}
}

func openPTY(t *testing.T) (*os.File, *os.File) {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Skip("no pseudo-terminals here:", err)
	}
	name, err := ptyName(master)
	if err != nil {
		_ = master.Close()
		t.Skip("cannot unlock a pseudo-terminal:", err)
	}
	slave, err := os.OpenFile(name, os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		_ = master.Close()
		t.Skip("cannot open the pty side:", err)
	}
	return master, slave
}

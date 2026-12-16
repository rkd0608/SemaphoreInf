package term

import (
	"bufio"
	"errors"
	"io"
	"os"
	"strings"
)

var errNoTerminal = errors.New("not a terminal")

// ReadHidden asks for a value on prompt without echoing what is typed, and reads one line
// of at most limit bytes from in, which must be a terminal. The line ending is dropped.
func ReadHidden(in *os.File, prompt io.Writer, label string, limit int) (string, error) {
	if !IsTerminal(in) {
		return "", errNoTerminal
	}
	_, _ = io.WriteString(prompt, label)
	var line string
	err := withoutEcho(in.Fd(), func() error {
		var err error
		line, err = bufio.NewReader(io.LimitReader(in, int64(limit)+2)).ReadString('\n')
		if errors.Is(err, io.EOF) && line != "" {
			err = nil
		}
		return err
	})
	_, _ = io.WriteString(prompt, "\n") // the typed newline was not echoed
	return strings.TrimRight(line, "\r\n"), err
}

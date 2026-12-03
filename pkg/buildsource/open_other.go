//go:build !darwin && !linux

package buildsource

import (
	"errors"
	"os"
)

func openRegular(_ *os.Root, _ string) (*os.File, error) {
	return nil, errors.New("source capture requires Linux or macOS")
}

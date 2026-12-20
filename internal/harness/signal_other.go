//go:build windows

package harness

import (
	"errors"
	"os"
)

func pauseProcess(*os.Process) error {
	return errors.New("process pause unsupported on Windows")
}

func resumeProcess(*os.Process) error {
	return errors.New("process resume unsupported on Windows")
}

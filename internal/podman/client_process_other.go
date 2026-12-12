//go:build !linux && !darwin

package podman

import (
	"os"
	"os/exec"
)

func configureClientProcess(cmd *exec.Cmd, _ bool) func(os.Signal) error {
	return func(signal os.Signal) error { return cmd.Process.Signal(signal) }
}

func saveClientTerminal(_ *execTerminal) func() { return func() {} }

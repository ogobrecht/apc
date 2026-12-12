//go:build linux || darwin

package podman

import (
	"os"
	"os/exec"
	"syscall"
	"unsafe"
)

func configureClientProcess(cmd *exec.Cmd, isolate bool) func(os.Signal) error {
	if !isolate {
		return func(signal os.Signal) error { return cmd.Process.Signal(signal) }
	}
	// A foreground terminal needs the original process group. For pipes,
	// isolate the command so APC can forward the signal once to the whole
	// Podman process tree, including rootless re-exec and SSH.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	sendGroup := func(signal os.Signal) error {
		err := syscall.Kill(-cmd.Process.Pid, signal.(syscall.Signal))
		if err == syscall.ESRCH {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.Cancel = func() error { return sendGroup(syscall.SIGKILL) }
	return sendGroup
}

func saveClientTerminal(terminal *execTerminal) func() {
	var state syscall.Termios
	if terminal == nil || execIoctl(terminal.in, getExecTermios, unsafe.Pointer(&state)) != nil {
		return func() {}
	}
	return func() { _ = execIoctl(terminal.in, setExecTermios, unsafe.Pointer(&state)) }
}

//go:build linux || darwin

package projectstate

import (
	"os"
	"syscall"
)

func killStatePeer(process *os.Process) error {
	return process.Kill()
}

func statePeerWasKilled(state *os.ProcessState) bool {
	return state.Sys().(syscall.WaitStatus).Signal() == syscall.SIGKILL
}

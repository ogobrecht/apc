package projectstate

import (
	"os"
	"syscall"
)

// os.Process.Kill uses exit code 1 on Windows, which is also the code for a
// failed Go test. Use a distinct code to verify the writer was interrupted.
const statePeerKillCode = 0xA13

func killStatePeer(process *os.Process) error {
	handle, err := syscall.OpenProcess(syscall.PROCESS_TERMINATE, false, uint32(process.Pid))
	if err != nil {
		return os.NewSyscallError("OpenProcess", err)
	}
	defer syscall.CloseHandle(handle)
	return os.NewSyscallError("TerminateProcess", syscall.TerminateProcess(handle, statePeerKillCode))
}

func statePeerWasKilled(state *os.ProcessState) bool {
	return state.ExitCode() == statePeerKillCode
}

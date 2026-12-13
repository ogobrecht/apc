package podman

import (
	"os"
	"os/exec"
	"syscall"
)

func isolatePrivateExecProcess(cmd *exec.Cmd) {
	// Keep the socket available for session cleanup when Ctrl+C reaches APC.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func isOwnedExecSocket(path string) bool {
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSocket == 0 {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Geteuid())
}

package podman

import (
	"syscall"
	"unsafe"
)

const (
	getExecTermios = syscall.TIOCGETA
	setExecTermios = syscall.TIOCSETA
)

func pollExecInput(fd *execPollFD) (uintptr, syscall.Errno) {
	n, _, err := syscall.Syscall(syscall.SYS_POLL, uintptr(unsafe.Pointer(fd)), 1, 100)
	return n, err
}

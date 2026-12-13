package podman

import (
	"syscall"
	"time"
	"unsafe"
)

const (
	getExecTermios = syscall.TCGETS
	setExecTermios = syscall.TCSETS
)

func pollExecInput(fd *execPollFD) (uintptr, syscall.Errno) {
	timeout := syscall.NsecToTimespec(int64(100 * time.Millisecond))
	n, _, err := syscall.Syscall6(syscall.SYS_PPOLL, uintptr(unsafe.Pointer(fd)), 1, uintptr(unsafe.Pointer(&timeout)), 0, 0, 0)
	return n, err
}

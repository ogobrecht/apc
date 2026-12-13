//go:build linux || darwin

package cli

import (
	"io"
	"os"
	"syscall"
	"unsafe"
)

func terminalColor(out io.Writer) (bool, func()) {
	file, ok := out.(*os.File)
	if !ok {
		return false, func() {}
	}
	conn, err := file.SyscallConn()
	if err != nil {
		return false, func() {}
	}
	var terminal bool
	err = conn.Control(func(fd uintptr) {
		var termios syscall.Termios
		_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, terminalAttributes, uintptr(unsafe.Pointer(&termios)))
		terminal = errno == 0
	})
	return err == nil && terminal, func() {}
}

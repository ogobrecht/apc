//go:build linux || darwin

package podman

import (
	"context"
	"io"
	"os"
	"syscall"
	"unsafe"
)

func execIoctl(file *os.File, request uintptr, argument unsafe.Pointer) error {
	conn, err := file.SyscallConn()
	if err != nil {
		return err
	}
	var ioctlErr syscall.Errno
	if err := conn.Control(func(fd uintptr) {
		_, _, ioctlErr = syscall.Syscall(syscall.SYS_IOCTL, fd, request, uintptr(argument))
	}); err != nil {
		return err
	}
	if ioctlErr != 0 {
		return ioctlErr
	}
	return nil
}

func isExecTerminal(file *os.File) bool {
	var state syscall.Termios
	return execIoctl(file, getExecTermios, unsafe.Pointer(&state)) == nil
}

func (terminal *execTerminal) raw() (func(), error) {
	var state syscall.Termios
	if err := execIoctl(terminal.in, getExecTermios, unsafe.Pointer(&state)); err != nil {
		return nil, err
	}
	raw := state
	raw.Iflag &^= syscall.IGNBRK | syscall.BRKINT | syscall.PARMRK | syscall.ISTRIP | syscall.INLCR | syscall.IGNCR | syscall.ICRNL | syscall.IXON
	raw.Oflag &^= syscall.OPOST
	raw.Lflag &^= syscall.ECHO | syscall.ECHONL | syscall.ICANON | syscall.ISIG | syscall.IEXTEN
	raw.Cflag &^= syscall.CSIZE | syscall.PARENB
	raw.Cflag |= syscall.CS8
	raw.Cc[syscall.VMIN], raw.Cc[syscall.VTIME] = 1, 0
	if err := execIoctl(terminal.in, setExecTermios, unsafe.Pointer(&raw)); err != nil {
		return nil, err
	}
	return func() { _ = execIoctl(terminal.in, setExecTermios, unsafe.Pointer(&state)) }, nil
}

func (terminal *execTerminal) size() (width, height uint16) {
	var size struct{ rows, columns, x, y uint16 }
	if execIoctl(terminal.out, syscall.TIOCGWINSZ, unsafe.Pointer(&size)) != nil {
		return 0, 0
	}
	return size.columns, size.rows
}

// Poll native stdin so a completed exec does not leave a reader behind on
// the terminal or on a pipe whose writer is still open.
func execInput(ctx context.Context, input io.Reader) (io.Reader, bool) {
	file, ok := input.(*os.File)
	if !ok {
		return input, false
	}
	return execFileInput{ctx: ctx, file: file}, true
}

type execFileInput struct {
	ctx  context.Context
	file *os.File
}

type execPollFD struct {
	fd      int32
	events  int16
	revents int16
}

func (input execFileInput) Read(p []byte) (int, error) {
	const pollIn = 1
	fd := execPollFD{fd: int32(input.file.Fd()), events: pollIn}
	for {
		if err := input.ctx.Err(); err != nil {
			return 0, err
		}
		n, err := pollExecInput(&fd)
		if err == syscall.EINTR {
			continue
		}
		if err != 0 {
			return 0, err
		}
		if n != 0 && input.ctx.Err() == nil {
			return input.file.Read(p)
		}
	}
}

package podman

import (
	"os"
	"syscall"
	"unsafe"
)

func isExecTerminal(file *os.File) bool {
	var mode uint32
	return syscall.GetConsoleMode(syscall.Handle(file.Fd()), &mode) == nil
}

func (terminal *execTerminal) raw() (func(), error) {
	const (
		processedInput     = 0x0001
		lineInput          = 0x0002
		echoInput          = 0x0004
		virtualTerminalIn  = 0x0200
		virtualTerminalOut = 0x0004
	)
	setMode := syscall.NewLazyDLL("kernel32.dll").NewProc("SetConsoleMode")
	in, out := syscall.Handle(terminal.in.Fd()), syscall.Handle(terminal.out.Fd())
	var inMode, outMode uint32
	if err := syscall.GetConsoleMode(in, &inMode); err != nil {
		return nil, err
	}
	if err := syscall.GetConsoleMode(out, &outMode); err != nil {
		return nil, err
	}
	mode := inMode &^ (processedInput | lineInput | echoInput)
	result, _, err := setMode.Call(uintptr(in), uintptr(mode|virtualTerminalIn))
	if result == 0 {
		return nil, err
	}
	result, _, err = setMode.Call(uintptr(out), uintptr(outMode|virtualTerminalOut))
	if result == 0 {
		_, _, _ = setMode.Call(uintptr(in), uintptr(inMode))
		return nil, err
	}
	return func() {
		_, _, _ = setMode.Call(uintptr(out), uintptr(outMode))
		_, _, _ = setMode.Call(uintptr(in), uintptr(inMode))
	}, nil
}

func (terminal *execTerminal) size() (width, height uint16) {
	type coordinate struct{ x, y int16 }
	var info struct {
		size, cursor coordinate
		attributes   uint16
		window       struct{ left, top, right, bottom int16 }
		maximum      coordinate
	}
	proc := syscall.NewLazyDLL("kernel32.dll").NewProc("GetConsoleScreenBufferInfo")
	result, _, _ := proc.Call(terminal.out.Fd(), uintptr(unsafe.Pointer(&info)))
	if result == 0 {
		return 0, 0
	}
	return uint16(info.window.right - info.window.left + 1), uint16(info.window.bottom - info.window.top + 1)
}

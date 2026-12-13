package cli

import (
	"io"
	"os"
	"syscall"
)

func terminalColor(out io.Writer) (bool, func()) {
	file, ok := out.(*os.File)
	if !ok {
		return false, func() {}
	}
	const enableVirtualTerminalProcessing = 0x0004
	handle := syscall.Handle(file.Fd())
	var mode uint32
	if err := syscall.GetConsoleMode(handle, &mode); err != nil {
		return false, func() {}
	}
	if mode&enableVirtualTerminalProcessing != 0 {
		return true, func() {}
	}
	setMode := syscall.NewLazyDLL("kernel32.dll").NewProc("SetConsoleMode")
	result, _, _ := setMode.Call(uintptr(handle), uintptr(mode|enableVirtualTerminalProcessing))
	if result == 0 {
		return false, func() {}
	}
	return true, func() {
		_, _, _ = setMode.Call(uintptr(handle), uintptr(mode))
	}
}

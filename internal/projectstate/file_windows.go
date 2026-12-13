package projectstate

import (
	"errors"
	"os"
	"runtime"
	"syscall"
	"unsafe"
)

const nonblock = 0

var lockFileEx = syscall.NewLazyDLL("kernel32.dll").NewProc("LockFileEx")

func tryLock(file *os.File) (bool, error) {
	const (
		failImmediately = 0x1
		exclusiveLock   = 0x2
		lockViolation   = syscall.Errno(33)
	)
	var offset syscall.Overlapped
	ok, _, err := lockFileEx.Call(file.Fd(), failImmediately|exclusiveLock, 0, 1, 0, uintptr(unsafe.Pointer(&offset)))
	runtime.KeepAlive(file)
	switch {
	case ok != 0:
		return true, nil
	case errors.Is(err, lockViolation):
		return false, nil
	default:
		return false, err
	}
}

func linkCount(file *os.File, _ os.FileInfo) (uint64, error) {
	var info syscall.ByHandleFileInformation
	err := syscall.GetFileInformationByHandle(syscall.Handle(file.Fd()), &info)
	runtime.KeepAlive(file)
	return uint64(info.NumberOfLinks), err
}

package downloads

import (
	"errors"
	"os"
	"runtime"
	"strconv"
	"syscall"
)

const nonblock = 0

func identify(file *os.File, _ os.FileInfo) (string, uint64, error) {
	var info syscall.ByHandleFileInformation
	err := syscall.GetFileInformationByHandle(syscall.Handle(file.Fd()), &info)
	runtime.KeepAlive(file)
	volume := strconv.FormatUint(uint64(info.VolumeSerialNumber), 16)
	index := uint64(info.FileIndexHigh)<<32 | uint64(info.FileIndexLow)
	if err == nil && index == 0 {
		err = errors.New("filesystem did not report a file identity")
	}
	return volume + ":" + strconv.FormatUint(index, 16), uint64(info.NumberOfLinks), err
}

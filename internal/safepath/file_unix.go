//go:build linux || darwin

package safepath

import (
	"errors"
	"os"
	"strconv"
	"syscall"
)

// Nonblock prevents an unexpected FIFO from blocking a file open where supported.
const Nonblock = syscall.O_NONBLOCK

// Identify returns the filesystem identity and link count of an opened file.
func Identify(_ *os.File, info os.FileInfo) (string, uint64, error) {
	stat := info.Sys().(*syscall.Stat_t)
	if stat.Ino == 0 {
		return "", 0, errors.New("filesystem did not report a file identity")
	}
	return fileID(uint64(stat.Dev), stat.Ino), uint64(stat.Nlink), nil
}

func fileID(volume, index uint64) string {
	return strconv.FormatUint(volume, 16) + ":" + strconv.FormatUint(index, 16)
}

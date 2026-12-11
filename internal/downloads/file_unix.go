//go:build linux || darwin

package downloads

import (
	"errors"
	"os"
	"strconv"
	"syscall"
)

const nonblock = syscall.O_NONBLOCK

func identify(_ *os.File, info os.FileInfo) (string, uint64, error) {
	stat := info.Sys().(*syscall.Stat_t)
	if stat.Ino == 0 {
		return "", 0, errors.New("filesystem did not report a file identity")
	}
	return fileID(uint64(stat.Dev), stat.Ino), uint64(stat.Nlink), nil
}

func fileID(volume, index uint64) string {
	return strconv.FormatUint(volume, 16) + ":" + strconv.FormatUint(index, 16)
}

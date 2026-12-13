package downloads

import (
	"errors"
	"os"
	"strconv"
	"strings"
)

// Linux bind mounts may share a device number with the surrounding tree.
func directoryVolume(file *os.File, _ os.FileInfo) (string, error) {
	data, err := os.ReadFile("/proc/self/fdinfo/" + strconv.FormatUint(uint64(file.Fd()), 10))
	if err != nil {
		return "", err
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		if id, ok := strings.CutPrefix(line, "mnt_id:"); ok && strings.TrimSpace(id) != "" {
			return strings.TrimSpace(id), nil
		}
	}
	return "", errors.New("filesystem did not report a mount identity")
}

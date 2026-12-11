//go:build darwin || windows

package downloads

import (
	"os"
	"strings"
)

func directoryVolume(file *os.File, info os.FileInfo) (string, error) {
	id, _, err := identify(file, info)
	volume, _, _ := strings.Cut(id, ":")
	return volume, err
}

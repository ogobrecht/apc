//go:build darwin || windows

package downloads

import (
	"os"
	"strings"

	"github.com/ogobrecht/apc/internal/safepath"
)

func directoryVolume(file *os.File, info os.FileInfo) (string, error) {
	id, _, err := safepath.Identify(file, info)
	volume, _, _ := strings.Cut(id, ":")
	return volume, err
}

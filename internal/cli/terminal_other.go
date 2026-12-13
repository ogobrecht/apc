//go:build !linux && !darwin && !windows

package cli

import "io"

func terminalColor(io.Writer) (bool, func()) {
	return false, func() {}
}

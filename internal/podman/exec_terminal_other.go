//go:build !linux && !darwin && !windows

package podman

import "os"

func isExecTerminal(*os.File) bool { return false }

func (*execTerminal) raw() (func(), error) { return func() {}, nil }

func (*execTerminal) size() (uint16, uint16) { return 0, 0 }
